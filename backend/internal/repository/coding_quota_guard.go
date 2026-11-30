package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
)

var (
	spikeRateExplosionMinDelta = decimal.NewFromInt(15)
	spikeRateExplosionFactor   = decimal.NewFromInt(8)
	spikeIdleGapMinDelta       = decimal.NewFromInt(20)
	spikeEmptyJumpMinDelta     = decimal.NewFromInt(40)
	spikeEmptyJumpMinAfterUsed = decimal.NewFromInt(95)
)

const (
	spikeIdleGapMinDuration = 30 * time.Minute
	spikeIdleGapMinFlatObs  = 2
)

// detectCodingSpikeAnomaly inspects a positive official-usage increment before
// allocation. When the jump is provably incompatible with gateway consumption
// (e.g., Ultra $200 expiring to Free and jumping 4% -> 100% two hours after the
// last request), it trips the circuit breaker instead of overcharging students
// or poisoning points_per_weight.
func detectCodingSpikeAnomaly(
	ctx context.Context,
	tx *sql.Tx,
	v service.OfficialQuotaObservation,
	m codingMeter,
	delta decimal.Decimal,
	pendingCount int,
	totalWeight decimal.Decimal,
	maxCompletedAt time.Time,
) ([]byte, bool, error) {
	afterUsed := m.Used.Add(delta)
	var anomaly *service.CodingMeterAnomaly

	// Condition A: Calibrated rate explosion.
	// Only fires when a trustworthy same-window points_per_weight baseline already
	// exists, delta >= 15 points, and the implied rate exceeds 8x that baseline.
	if pendingCount > 0 &&
		delta.GreaterThanOrEqual(spikeRateExplosionMinDelta) &&
		m.PointsPerWeight != nil &&
		m.PointsPerWeight.IsPositive() &&
		totalWeight.IsPositive() {
		impliedRate := delta.Div(totalWeight)
		threshold := m.PointsPerWeight.Mul(spikeRateExplosionFactor)
		if impliedRate.GreaterThan(threshold) {
			anomaly = &service.CodingMeterAnomaly{
				Kind:          service.SubscriptionSpikeGuardKind,
				Reason:        "rate_explosion",
				AccountID:     v.AccountID,
				Purpose:       v.Purpose,
				BeforeUsed:    m.Used.StringFixed(4),
				AfterUsed:     afterUsed.StringFixed(4),
				Delta:         delta.StringFixed(4),
				PendingCount:  pendingCount,
				PendingWeight: totalWeight.StringFixed(6),
				BaselineRate:  m.PointsPerWeight.StringFixed(8),
				ImpliedRate:   impliedRate.StringFixed(8),
				ObservedAt:    v.ObservedAt.UTC(),
				WindowEnd:     v.WindowEnd.UTC(),
			}
		}
	}

	// Condition B: Idle-gap massive jump.
	// Even without an established baseline rate, if all pending requests finished
	// at least 30 minutes before the jump and at least 2 processed flat readings
	// stayed at m.Used in between, a >= 20% jump cannot belong to those requests.
	if anomaly == nil &&
		pendingCount > 0 &&
		delta.GreaterThanOrEqual(spikeIdleGapMinDelta) &&
		!maxCompletedAt.IsZero() &&
		v.ObservedAt.Sub(maxCompletedAt) >= spikeIdleGapMinDuration {
		var flatCount int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM coding_quota_observations
 WHERE account_id=$1 AND purpose=$2 AND processed AND observed_at>$3 AND observed_at<$4
 AND used=$5::numeric AND window_end BETWEEN $6::timestamptz-INTERVAL '5 minutes' AND $6::timestamptz+INTERVAL '5 minutes'`,
			v.AccountID, v.Purpose, maxCompletedAt.UTC(), v.ObservedAt.UTC(), m.Used.String(), v.WindowEnd.UTC()).Scan(&flatCount)
		if err != nil {
			return nil, false, err
		}
		if flatCount >= spikeIdleGapMinFlatObs {
			anomaly = &service.CodingMeterAnomaly{
				Kind:          service.SubscriptionSpikeGuardKind,
				Reason:        "idle_gap_spike",
				AccountID:     v.AccountID,
				Purpose:       v.Purpose,
				BeforeUsed:    m.Used.StringFixed(4),
				AfterUsed:     afterUsed.StringFixed(4),
				Delta:         delta.StringFixed(4),
				PendingCount:  pendingCount,
				PendingWeight: totalWeight.StringFixed(6),
				FlatObsCount:  flatCount,
				IdleSeconds:   int64(v.ObservedAt.Sub(maxCompletedAt).Seconds()),
				ObservedAt:    v.ObservedAt.UTC(),
				WindowEnd:     v.WindowEnd.UTC(),
			}
			if m.PointsPerWeight != nil && m.PointsPerWeight.IsPositive() {
				anomaly.BaselineRate = m.PointsPerWeight.StringFixed(8)
			}
		}
	}

	// Condition C: Empty jump straight to saturation (e.g. >= 40% jump to >= 95%
	// with zero pending requests). No student is affected, but recording the spike
	// surfaces the suspected downgrade to operators immediately.
	if anomaly == nil &&
		pendingCount == 0 &&
		delta.GreaterThanOrEqual(spikeEmptyJumpMinDelta) &&
		afterUsed.GreaterThanOrEqual(spikeEmptyJumpMinAfterUsed) {
		anomaly = &service.CodingMeterAnomaly{
			Kind:       service.SubscriptionSpikeGuardKind,
			Reason:     "empty_saturation_jump",
			AccountID:  v.AccountID,
			Purpose:    v.Purpose,
			BeforeUsed: m.Used.StringFixed(4),
			AfterUsed:  afterUsed.StringFixed(4),
			Delta:      delta.StringFixed(4),
			ObservedAt: v.ObservedAt.UTC(),
			WindowEnd:  v.WindowEnd.UTC(),
		}
	}

	if anomaly == nil {
		return nil, false, nil
	}
	raw, err := json.Marshal(anomaly)
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

// ListCodingMeterAnomalies returns active spike-guard anomalies keyed by parent
// account ID so UsageMonitorView can surface them without altering the parent
// query for tests that do not create coding_quota_meters.
func (r *UsageMonitorRepository) ListCodingMeterAnomalies(ctx context.Context) (map[int64]service.CodingMeterAnomaly, error) {
	if err := r.ready(); err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT account_id, anomaly_evidence::text
 FROM coding_quota_meters
 WHERE anomaly_at IS NOT NULL AND COALESCE(anomaly_evidence->>'kind', '') = $1`, service.SubscriptionSpikeGuardKind)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[int64]service.CodingMeterAnomaly)
	for rows.Next() {
		var accountID int64
		var raw string
		if err := rows.Scan(&accountID, &raw); err != nil {
			return nil, err
		}
		var item service.CodingMeterAnomaly
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			continue
		}
		out[accountID] = item
	}
	return out, rows.Err()
}

// ResetCodingMeterBaseline explicitly recalibrates one parent account's meter
// cursor after an admin confirms a subscription renewal or plan tier change.
// Historical requests, observations, capacity events, and personal periods stay
// completely intact and immutable.
func (r *UsageMonitorRepository) ResetCodingMeterBaseline(
	ctx context.Context,
	in service.CodingMeterBaselineResetInput,
) (res service.CodingMeterBaselineResetResult, err error) {
	if err := r.ready(); err != nil {
		return res, err
	}
	if in.AccountID <= 0 || (in.Purpose != service.PurposeOpenAI && in.Purpose != service.PurposeGrok) {
		return res, fmt.Errorf("valid parent account_id and coding purpose are required")
	}
	usedText := in.UsedPercent
	if usedText == "" {
		usedText = "0"
	}
	usedVal, parseErr := decimal.NewFromString(usedText)
	if parseErr != nil || usedVal.IsNegative() || usedVal.GreaterThan(decimal.NewFromInt(100)) {
		return res, fmt.Errorf("invalid meter baseline used_percent %q", in.UsedPercent)
	}
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) && err == nil {
			err = rollbackErr
		}
	}()
	if err = lockCodingMeter(ctx, tx, in.AccountID); err != nil {
		return res, err
	}

	var prevWindow time.Time
	var prevUsed string
	var prevRate sql.NullString
	scanErr := tx.QueryRowContext(ctx, `SELECT window_end, used::text, points_per_weight::text
 FROM coding_quota_meters WHERE account_id=$1 FOR UPDATE`, in.AccountID).Scan(&prevWindow, &prevUsed, &prevRate)

	res = service.CodingMeterBaselineResetResult{
		AccountID:          in.AccountID,
		Purpose:            in.Purpose,
		NewUsed:            usedVal.StringFixed(8),
		CalibrationStarted: now,
	}

	switch {
	case errors.Is(scanErr, sql.ErrNoRows):
		if in.WindowEnd != nil && !in.WindowEnd.IsZero() {
			end := in.WindowEnd.UTC()
			_, err = tx.ExecContext(ctx, `INSERT INTO coding_quota_meters(
 account_id, purpose, window_end, observed_at, used, points_per_weight, calibration_started_at, anomaly_at, anomaly_evidence, updated_at)
 VALUES($1, $2, $3, $4, $5, NULL, $4, NULL, NULL, NOW())`,
				in.AccountID, in.Purpose, end, now, usedVal.StringFixed(8))
			if err != nil {
				return res, err
			}
			res.WindowEnd = &end
		}
	case scanErr != nil:
		return res, scanErr
	default:
		res.MeterExisted = true
		res.PreviousUsed = prevUsed
		if prevRate.Valid {
			res.PreviousRate = prevRate.String
		}
		targetEnd := prevWindow.UTC()
		if in.WindowEnd != nil && !in.WindowEnd.IsZero() {
			targetEnd = in.WindowEnd.UTC()
		}
		_, err = tx.ExecContext(ctx, `UPDATE coding_quota_meters
 SET window_end=$2, observed_at=$3, used=$4, points_per_weight=NULL,
     calibration_started_at=$3, anomaly_at=NULL, anomaly_evidence=NULL, updated_at=NOW()
 WHERE account_id=$1`,
			in.AccountID, targetEnd, now, usedVal.StringFixed(8))
		if err != nil {
			return res, err
		}
		res.WindowEnd = &targetEnd
	}

	// Mark pre-reset pending requests as unmetered so old-plan requests never
	// dilute or distort the first tick of the new subscription plan.
	tag, err := tx.ExecContext(ctx, `UPDATE coding_quota_requests SET state='unmetered', updated_at=NOW()
 WHERE account_id=$1 AND purpose=$2 AND metering_source='subscription' AND state='pending' AND started_at<$3`,
		in.AccountID, in.Purpose, now)
	if err != nil {
		return res, err
	}
	if affected, aErr := tag.RowsAffected(); aErr == nil {
		res.UnmeteredPending = affected
	}

	if err = tx.Commit(); err != nil {
		return res, err
	}
	return res, nil
}

