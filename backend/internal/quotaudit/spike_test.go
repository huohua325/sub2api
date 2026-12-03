package quotaudit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func grokDowngradeSpikeFixture() Snapshot {
	base := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	jumpAt := time.Date(2026, 11, 29, 10, 41, 25, 0, time.UTC)
	settledAt := jumpAt.Add(2 * time.Second)

	// Normal Ultra consumption: 0% -> 4% across 20 weight (~0.20 pts/weight),
	// then 2 hours of flat 4% readings, followed by Ultra expiring to Free (4% -> 100%)
	// which dumped +96.0000 onto 24 equal-weight pending requests (4.0000 pts each).
	obs := []Observation{
		{ID: 100, AccountID: 14, Purpose: "grok", At: base, End: end, Used: "0", Source: "grok_billing", Processed: true},
		{ID: 101, AccountID: 14, Purpose: "grok", At: base.Add(10 * time.Minute), End: end, Used: "4", Source: "grok_billing", Processed: true},
		{ID: 102, AccountID: 14, Purpose: "grok", At: base.Add(40 * time.Minute), End: end, Used: "4", Source: "grok_billing", Processed: true},
		{ID: 103, AccountID: 14, Purpose: "grok", At: base.Add(90 * time.Minute), End: end, Used: "4", Source: "grok_billing", Processed: true},
		{ID: 104, AccountID: 14, Purpose: "grok", At: base.Add(140 * time.Minute), End: end, Used: "4", Source: "grok_billing", Processed: true},
		{ID: 105, AccountID: 14, Purpose: "grok", At: jumpAt, End: end, Used: "100", Source: "grok_billing", Processed: true},
	}

	reqs := make([]Request, 0, 28)
	// Prior normal settled requests: total weight 20, total points 4 (0.20 pts/weight).
	for i := 0; i < 4; i++ {
		ts := base.Add(time.Duration(i+1) * time.Minute)
		reqs = append(reqs, Request{
			ID:          int64(77000 + i),
			AccountID:   14,
			UserID:      9,
			Purpose:     "grok",
			StartedAt:   ts.Add(-time.Second),
			CompletedAt: ts,
			End:         &end,
			Weight:      "5",
			Points:      "1.00000000",
			State:       "settled",
			UpdatedAt:   base.Add(11 * time.Minute),
		})
	}
	// 24 pending requests completed around base+15m..base+20m, later hit by +96 at jumpAt.
	for i := 0; i < 24; i++ {
		ts := base.Add(15*time.Minute + time.Duration(i)*10*time.Second)
		reqs = append(reqs, Request{
			ID:          int64(77029 + i),
			AccountID:   14,
			UserID:      9,
			Purpose:     "grok",
			StartedAt:   ts.Add(-time.Second),
			CompletedAt: ts,
			End:         &end,
			Weight:      "1",
			Points:      "4.00000000",
			State:       "settled",
			UpdatedAt:   settledAt,
		})
	}

	return Snapshot{
		AccountID:    14,
		From:         base.Add(-time.Minute),
		To:           jumpAt.Add(time.Hour),
		Observations: obs,
		Requests:     reqs,
	}
}

func TestBuildSpikeDetectsGrokDowngradeJumpDeterministically(t *testing.T) {
	snap := grokDowngradeSpikeFixture()
	plan, err := BuildSpike(snap)
	require.NoError(t, err)
	require.Empty(t, plan.Review)
	require.Len(t, plan.Episodes, 1)

	ep := plan.Episodes[0]
	require.Equal(t, "same-window-recovery-v1", plan.Algorithm)
	require.Contains(t, ep.ID, "spike:")
	require.Equal(t, "rate_explosion", ep.Reason)
	require.Equal(t, "96.00000000", ep.Credit)
	require.Len(t, ep.Entries, 24)
	require.Equal(t, int64(77029), ep.Entries[0].RequestID)
	require.Equal(t, "4.00000000", ep.Entries[0].Before)
	require.Equal(t, "-4.00000000", ep.Entries[0].Delta)

	// Reordering inputs must yield the exact same plan and digest.
	reordered := grokDowngradeSpikeFixture()
	reordered.Observations[0], reordered.Observations[5] = reordered.Observations[5], reordered.Observations[0]
	reordered.Requests[0], reordered.Requests[len(reordered.Requests)-1] = reordered.Requests[len(reordered.Requests)-1], reordered.Requests[0]
	plan2, err := BuildSpike(reordered)
	require.NoError(t, err)
	require.Equal(t, plan, plan2)
	require.Equal(t, Digest(plan), Digest(plan2))
}

func TestBuildSpikeDetectsIdleGapWithoutPriorBaseline(t *testing.T) {
	snap := grokDowngradeSpikeFixture()
	// Remove the 4 prior baseline requests so only idle-gap detection can fire.
	snap.Requests = snap.Requests[4:]
	plan, err := BuildSpike(snap)
	require.NoError(t, err)
	require.Len(t, plan.Episodes, 1)
	require.Equal(t, "idle_gap_spike", plan.Episodes[0].Reason)
	require.Equal(t, "96.00000000", plan.Episodes[0].Credit)
}

func TestBuildSpikeIgnoresNormalHeavyConsumption(t *testing.T) {
	base := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	end := base.Add(7 * 24 * time.Hour)
	// Baseline: 10 points over weight 10 (rate = 1.0).
	// Next increment: +20 points over weight 18 (rate = 1.11, well below 8x) within 5 minutes.
	snap := Snapshot{
		AccountID: 14,
		From:      base.Add(-time.Minute),
		To:        base.Add(time.Hour),
		Observations: []Observation{
			{ID: 1, AccountID: 14, Purpose: "grok", At: base, End: end, Used: "0", Processed: true},
			{ID: 2, AccountID: 14, Purpose: "grok", At: base.Add(5 * time.Minute), End: end, Used: "10", Processed: true},
			{ID: 3, AccountID: 14, Purpose: "grok", At: base.Add(10 * time.Minute), End: end, Used: "30", Processed: true},
		},
		Requests: []Request{
			{ID: 10, AccountID: 14, UserID: 1, Purpose: "grok", StartedAt: base, CompletedAt: base.Add(2 * time.Minute), End: &end, Weight: "10", Points: "10.00000000", State: "settled", UpdatedAt: base.Add(5 * time.Minute)},
			{ID: 11, AccountID: 14, UserID: 2, Purpose: "grok", StartedAt: base.Add(6 * time.Minute), CompletedAt: base.Add(9 * time.Minute), End: &end, Weight: "18", Points: "20.00000000", State: "settled", UpdatedAt: base.Add(10 * time.Minute)},
		},
	}
	plan, err := BuildSpike(snap)
	require.NoError(t, err)
	require.Empty(t, plan.Episodes)
	require.Empty(t, plan.Review)
}

func TestBuildForModeAllCombinesRecoveryAndSpikeWithoutDuplicates(t *testing.T) {
	snap := grokDowngradeSpikeFixture()
	plan, err := BuildForMode(snap, ModeAll)
	require.NoError(t, err)
	require.Len(t, plan.Episodes, 1)
	require.Equal(t, "96.00000000", plan.Episodes[0].Credit)

	recSnap := recoveryFixture()
	recAll, err := BuildForMode(recSnap, ModeAll)
	require.NoError(t, err)
	require.Len(t, recAll.Episodes, 1)
	require.Equal(t, "1.00000000", recAll.Episodes[0].Credit)

	_, err = NormalizeMode("invalid")
	require.Error(t, err)
}

func TestBuildForModeAllDoesNotFlagPostRenewalTicksAfterDowngradeSpike(t *testing.T) {
	// Reproduce the exact 2026-11-29 -> 2026-12-03 Grok #14 timeline:
	// 4% -> 100% spike plateau on Nov 29, followed by Super $100 renewal on Nov 30
	// sharing the SAME official window_end and ticking normally 1% -> 2% -> 3%.
	makePostRenewalSnap := func(withBoundary bool) Snapshot {
		snap := grokDowngradeSpikeFixture()
		end := snap.Observations[0].End
		jumpAt := snap.Observations[5].At
		renewAt := jumpAt.Add(16 * time.Hour)
		snap.To = renewAt.Add(12 * time.Hour)

		// Sustained 100% downgrade plateau before renewal.
		snap.Observations = append(snap.Observations,
			Observation{ID: 106, AccountID: 14, Purpose: "grok", At: jumpAt.Add(time.Hour), End: end, Used: "100", Source: "grok_billing", Processed: true},
			Observation{ID: 107, AccountID: 14, Purpose: "grok", At: renewAt.Add(-30 * time.Minute), End: end, Used: "100", Source: "grok_billing", Processed: true},
			// Post-renewal normal usage on the SAME window_end: 1% -> 2% -> 3%.
			Observation{ID: 108, AccountID: 14, Purpose: "grok", At: renewAt.Add(time.Hour), End: end, Used: "1", Source: "grok_billing", Processed: true},
			Observation{ID: 109, AccountID: 14, Purpose: "grok", At: renewAt.Add(2 * time.Hour), End: end, Used: "2", Source: "grok_billing", Processed: true},
			Observation{ID: 110, AccountID: 14, Purpose: "grok", At: renewAt.Add(3 * time.Hour), End: end, Used: "3", Source: "grok_billing", Processed: true},
		)
		snap.Requests = append(snap.Requests,
			Request{ID: 78001, AccountID: 14, UserID: 3, Purpose: "grok", StartedAt: renewAt.Add(70 * time.Minute), CompletedAt: renewAt.Add(90 * time.Minute), End: &end, Weight: "4", Points: "1.00000000", State: "settled", UpdatedAt: renewAt.Add(2*time.Hour + time.Second)},
			Request{ID: 78002, AccountID: 14, UserID: 3, Purpose: "grok", StartedAt: renewAt.Add(130 * time.Minute), CompletedAt: renewAt.Add(150 * time.Minute), End: &end, Weight: "4", Points: "1.00000000", State: "settled", UpdatedAt: renewAt.Add(3*time.Hour + time.Second)},
		)
		if withBoundary {
			snap.BaselineBoundaries = []time.Time{renewAt}
		}
		return snap
	}

	// Both WITH calibration_started_at boundary AND WITHOUT (pure spike-plateau exclusion),
	// only the 1 real downgrade spike (96 pts) is emitted; post-renewal 1->2->3 ticks must NOT be flagged.
	for _, withBoundary := range []bool{true, false} {
		snap := makePostRenewalSnap(withBoundary)
		plan, err := BuildForMode(snap, ModeAll)
		require.NoError(t, err)
		require.Empty(t, plan.Review)
		require.Len(t, plan.Episodes, 1, "withBoundary=%v must emit only the spike episode", withBoundary)
		require.Contains(t, plan.Episodes[0].ID, "spike:")
		require.Equal(t, "96.00000000", plan.Episodes[0].Credit)
	}

	// A genuine replica jitter AFTER renewal (3% -> 2% -> 3%) is still detected.
	snap := makePostRenewalSnap(true)
	end := snap.Observations[0].End
	lastAt := snap.Observations[len(snap.Observations)-1].At
	snap.Observations = append(snap.Observations,
		Observation{ID: 111, AccountID: 14, Purpose: "grok", At: lastAt.Add(5 * time.Minute), End: end, Used: "2", Source: "grok_billing", Processed: true},
		Observation{ID: 112, AccountID: 14, Purpose: "grok", At: lastAt.Add(10 * time.Minute), End: end, Used: "3", Source: "grok_billing", Processed: true},
	)
	snap.Requests = append(snap.Requests,
		Request{ID: 78003, AccountID: 14, UserID: 3, Purpose: "grok", StartedAt: lastAt.Add(6 * time.Minute), CompletedAt: lastAt.Add(8 * time.Minute), End: &end, Weight: "4", Points: "1.00000000", State: "settled", UpdatedAt: lastAt.Add(10*time.Minute + time.Second)},
	)
	plan, err := BuildForMode(snap, ModeAll)
	require.NoError(t, err)
	require.Len(t, plan.Episodes, 2)
	require.Contains(t, plan.Episodes[0].ID, "recovery:")
	require.Equal(t, "1.00000000", plan.Episodes[0].Credit)
	require.Contains(t, plan.Episodes[1].ID, "spike:")
	require.Equal(t, "96.00000000", plan.Episodes[1].Credit)
}

func TestBuildRespectsBaselineBoundariesFromCapacityOrResync(t *testing.T) {
	base := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)
	end := base.Add(7 * 24 * time.Hour)
	capAt := base.Add(4 * time.Minute)
	snap := Snapshot{
		AccountID:          10,
		From:               base.Add(-time.Minute),
		To:                 base.Add(time.Hour),
		BaselineBoundaries: []time.Time{capAt},
		Observations: []Observation{
			{ID: 1, AccountID: 10, Purpose: "openai", At: base, End: end, Used: "31", Source: "codex_7d", Processed: true},
			{ID: 2, AccountID: 10, Purpose: "openai", At: capAt, End: end, Used: "16", Source: "codex_7d", Processed: true},
			{ID: 3, AccountID: 10, Purpose: "openai", At: capAt.Add(2 * time.Minute), End: end, Used: "17", Source: "codex_7d", Processed: true},
		},
		Requests: []Request{
			{ID: 50, AccountID: 10, UserID: 1, Purpose: "openai", StartedAt: capAt.Add(30 * time.Second), CompletedAt: capAt.Add(time.Minute), End: &end, Weight: "4", Points: "1.00000000", State: "settled", UpdatedAt: capAt.Add(3 * time.Minute)},
		},
	}
	plan, err := Build(snap)
	require.NoError(t, err)
	require.Empty(t, plan.Episodes)
	require.Empty(t, plan.Review)
}

