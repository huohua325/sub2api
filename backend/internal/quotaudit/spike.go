package quotaudit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

const (
	ModeRecovery = "recovery"
	ModeSpike    = "spike"
	ModeAll      = "all"

	spikeIdleMinDuration = 30 * time.Minute
	spikeIdleMinFlatObs  = 2
)

var (
	spikeRateMinDelta = decimal.NewFromInt(15)
	spikeRateFactor   = decimal.NewFromInt(8)
	spikeIdleMinDelta = decimal.NewFromInt(20)
)

// NormalizeMode validates and normalizes an audit planning mode.
func NormalizeMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ModeRecovery:
		return ModeRecovery, nil
	case ModeSpike:
		return ModeSpike, nil
	case ModeAll:
		return ModeAll, nil
	default:
		return "", fmt.Errorf("unsupported audit mode %q", raw)
	}
}

// BuildForMode constructs a deterministic, digest-pinnable reconciliation plan
// for either same-window recovery duplicates, non-consumption downgrade spikes,
// or both combined (never duplicating a request row across episodes).
func BuildForMode(s Snapshot, mode string) (Plan, error) {
	normalized, err := NormalizeMode(mode)
	if err != nil {
		return Plan{}, err
	}
	switch normalized {
	case ModeRecovery:
		return Build(s)
	case ModeSpike:
		return BuildSpike(s)
	default:
		spikePlan, err := BuildSpike(s)
		if err != nil {
			return Plan{}, err
		}
		plateaus := make([]spikePlateau, 0, len(spikePlan.Episodes))
		for _, ep := range spikePlan.Episodes {
			if afterVal, parseErr := decimal.NewFromString(ep.Recovery.Used); parseErr == nil {
				plateaus = append(plateaus, spikePlateau{
					Purpose:   ep.Recovery.Purpose,
					WindowEnd: ep.Recovery.End.UTC(),
					At:        ep.Recovery.At.UTC(),
					AfterUsed: afterVal,
				})
			}
		}
		recPlan, err := buildRecovery(s, plateaus)
		if err != nil {
			return Plan{}, err
		}
		seenReq := make(map[int64]struct{})
		for _, ep := range recPlan.Episodes {
			for _, entry := range ep.Entries {
				seenReq[entry.RequestID] = struct{}{}
			}
		}
		for _, ep := range spikePlan.Episodes {
			overlap := false
			for _, entry := range ep.Entries {
				if _, exists := seenReq[entry.RequestID]; exists {
					overlap = true
					break
				}
			}
			if overlap {
				recPlan.Review = append(recPlan.Review, Finding{
					ObservationID: ep.Recovery.ID,
					Reason:        "spike episode overlaps an existing recovery episode; review manually",
				})
				continue
			}
			recPlan.Episodes = append(recPlan.Episodes, ep)
			for _, entry := range ep.Entries {
				seenReq[entry.RequestID] = struct{}{}
			}
		}
		recPlan.Review = append(recPlan.Review, spikePlan.Review...)
		return recPlan, nil
	}
}

// BuildSpike detects proven non-consumption percentage jumps (e.g., mother
// account subscription expiring to Free and jumping 4% -> 100%) whose full
// delta was dumped onto one settled request batch.
func BuildSpike(s Snapshot) (Plan, error) {
	p := Plan{
		Algorithm: "same-window-recovery-v1",
		AccountID: s.AccountID,
		From:      s.From.UTC(),
		To:        s.To.UTC(),
		Episodes:  []Episode{},
		Review:    []Finding{},
	}
	if s.AccountID <= 0 || s.From.IsZero() || !s.To.After(s.From) || s.To.Sub(s.From) > 31*24*time.Hour {
		return p, fmt.Errorf("audit requires one account and a bounded interval of at most 31 days")
	}

	observations := make([]Observation, 0, len(s.Observations))
	for _, o := range s.Observations {
		if o.AccountID != s.AccountID || !o.Processed {
			continue
		}
		val, err := decimal.NewFromString(o.Used)
		if err != nil || val.IsNegative() || val.GreaterThan(decimal.NewFromInt(100)) {
			return p, fmt.Errorf("invalid observation %d", o.ID)
		}
		o.At, o.End = o.At.UTC(), o.End.UTC()
		observations = append(observations, o)
	}
	sort.Slice(observations, func(i, j int) bool {
		if observations[i].At.Equal(observations[j].At) {
			return observations[i].ID < observations[j].ID
		}
		return observations[i].At.Before(observations[j].At)
	})

	boundaries := sortedBoundaries(s.BaselineBoundaries)
	var cursor Observation
	var windowObs []Observation
	for _, o := range observations {
		if o.At.Before(s.From) || o.At.After(s.To) {
			continue
		}
		if cursor.ID == 0 ||
			moved(cursor.End, o.End) ||
			cursor.Purpose != o.Purpose ||
			o.Source == "codex_local_reset" ||
			baselineSegment(boundaries, o.At) != baselineSegment(boundaries, cursor.At) {
			cursor = o
			windowObs = []Observation{o}
			continue
		}
		if !o.At.After(cursor.At) {
			continue
		}
		val, _ := decimal.NewFromString(o.Used)
		prevVal, _ := decimal.NewFromString(cursor.Used)
		if val.LessThan(prevVal) {
			// High-water mark stays at cursor; lower readings are ignored.
			windowObs = append(windowObs, o)
			continue
		}
		if val.Equal(prevVal) {
			windowObs = append(windowObs, o)
			continue
		}

		delta := val.Sub(prevVal)
		if delta.GreaterThanOrEqual(spikeRateMinDelta) {
			if ep, finding, matched := spikeEpisode(s, cursor, o, delta, windowObs); matched {
				if finding != "" {
					p.Review = append(p.Review, Finding{ObservationID: o.ID, Reason: finding})
				} else {
					p.Episodes = append(p.Episodes, ep)
				}
			}
		}
		cursor = o
		windowObs = append(windowObs, o)
	}
	return p, nil
}

func spikeEpisode(s Snapshot, beforeObs, jumpObs Observation, delta decimal.Decimal, windowObs []Observation) (Episode, string, bool) {
	var batch []Request
	priorPoints := decimal.Zero
	priorWeight := decimal.Zero
	for _, r := range s.Requests {
		if r.AccountID != s.AccountID || r.State != "settled" || r.End == nil || moved(*r.End, jumpObs.End) {
			continue
		}
		if !r.CompletedAt.After(beforeObs.At) {
			if pts, err := decimal.NewFromString(r.Points); err == nil && pts.IsPositive() {
				if wt, wErr := decimal.NewFromString(r.Weight); wErr == nil && wt.IsPositive() {
					priorPoints = priorPoints.Add(pts)
					priorWeight = priorWeight.Add(wt)
				}
			}
			continue
		}
		if r.CompletedAt.After(beforeObs.At) && !r.CompletedAt.After(jumpObs.At) {
			batch = append(batch, r)
		}
	}
	if len(batch) == 0 {
		return Episode{}, "", false
	}
	sort.Slice(batch, func(i, j int) bool { return batch[i].ID < batch[j].ID })

	totalPoints := decimal.Zero
	totalWeight := decimal.Zero
	var maxCompleted time.Time
	for _, r := range batch {
		pts, err := decimal.NewFromString(r.Points)
		if err != nil || pts.IsNegative() {
			return Episode{}, "", false
		}
		w, err := decimal.NewFromString(r.Weight)
		if err != nil || !w.IsPositive() {
			return Episode{}, "", false
		}
		if !r.UpdatedAt.Equal(batch[0].UpdatedAt) || r.UpdatedAt.Before(jumpObs.At) {
			return Episode{}, "", false
		}
		totalPoints = totalPoints.Add(pts)
		totalWeight = totalWeight.Add(w)
		if r.CompletedAt.After(maxCompleted) {
			maxCompleted = r.CompletedAt
		}
	}
	if !totalPoints.Equal(delta) || !totalWeight.IsPositive() {
		return Episode{}, "", false
	}

	reason := ""
	if priorWeight.IsPositive() && priorPoints.IsPositive() {
		baselineRate := priorPoints.Div(priorWeight)
		impliedRate := delta.Div(totalWeight)
		if impliedRate.GreaterThan(baselineRate.Mul(spikeRateFactor)) {
			reason = "rate_explosion"
		}
	}
	if reason == "" && delta.GreaterThanOrEqual(spikeIdleMinDelta) && !maxCompleted.IsZero() && jumpObs.At.Sub(maxCompleted) >= spikeIdleMinDuration {
		beforeVal, _ := decimal.NewFromString(beforeObs.Used)
		flatCount := 0
		for _, wo := range windowObs {
			if wo.At.After(maxCompleted) && wo.At.Before(jumpObs.At) {
				if woVal, wErr := decimal.NewFromString(wo.Used); wErr == nil && woVal.Equal(beforeVal) {
					flatCount++
				}
			}
		}
		if flatCount >= spikeIdleMinFlatObs {
			reason = "idle_gap_spike"
		}
	}
	if reason == "" {
		return Episode{}, "", false
	}

	ep := Episode{
		Reason:   reason,
		High:     beforeObs,
		Drop:     beforeObs,
		Recovery: jumpObs,
		Credit:   delta.StringFixed(8),
		Entries:  make([]Entry, 0, len(batch)),
	}
	remaining := delta
	for i, r := range batch {
		w, _ := decimal.NewFromString(r.Weight)
		pts, _ := decimal.NewFromString(r.Points)
		share := delta.Mul(w).DivRound(totalWeight, 8)
		if share.GreaterThan(remaining) || i == len(batch)-1 {
			share = remaining
		}
		if !share.Equal(pts) {
			return ep, "original charges do not match deterministic allocation", true
		}
		remaining = remaining.Sub(share)
		if pts.IsPositive() {
			r.StartedAt, r.CompletedAt, r.UpdatedAt = r.StartedAt.UTC(), r.CompletedAt.UTC(), r.UpdatedAt.UTC()
			end := r.End.UTC()
			r.End = &end
			ep.Entries = append(ep.Entries, Entry{
				RequestID: r.ID,
				UserID:    r.UserID,
				Purpose:   r.Purpose,
				Before:    pts.StringFixed(8),
				Delta:     pts.Neg().StringFixed(8),
				Original:  r,
			})
		}
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("spike-v1:%d:%d:%d", s.AccountID, beforeObs.ID, jumpObs.ID)))
	ep.ID = "spike:" + hex.EncodeToString(sum[:])
	return ep, "", true
}

