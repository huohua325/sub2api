package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/quotaudit"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestCodingQuotaDBSpikeCircuitBreakerProtectsUsersAndRate(t *testing.T) {
	// Seed an active Grok parent (#14) alongside the default OpenAI parents (#10, #20).
	db, r, base := quotaTestDB(t, `INSERT INTO accounts(id,name,platform,type,credentials) VALUES(14,'Grok Build','grok','oauth','{}');
INSERT INTO account_groups VALUES(14,1);`)
	ctx := context.Background()
	end := base.Add(7 * 24 * time.Hour)

	observeGrok := func(at time.Time, used string) {
		require.NoError(t, r.ObserveCodingQuota(ctx, service.OfficialQuotaObservation{
			AccountID:  14,
			Purpose:    service.PurposeGrok,
			ObservedAt: at,
			WindowEnd:  end,
			Used:       used,
			Source:     "grok_billing",
		}))
	}

	// 1. Establish a normal calibrated baseline: 0% -> 4% over weight 20 (rate = 0.20 pts/weight).
	observeGrok(base, "0")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(time.Second)))
	quotaRequest(t, db, "grok-base-1", 1, 14, base.Add(2*time.Minute), "10", service.PurposeGrok)
	quotaRequest(t, db, "grok-base-2", 1, 14, base.Add(3*time.Minute), "10", service.PurposeGrok)
	observeGrok(base.Add(5*time.Minute), "4")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(6*time.Minute)))
	require.Equal(t, "4.00000000", quotaUsed(t, r, 1, base.Add(6*time.Minute), service.PurposeGrok).Used)

	var baseRate string
	require.NoError(t, db.QueryRow(`SELECT points_per_weight::text FROM coding_quota_meters WHERE account_id=14`).Scan(&baseRate))
	require.Equal(t, "0.200000000000", baseRate)

	// 2. Small pending work completes, followed by 2h of flat 4% readings, then subscription expires: 4% -> 100%!
	quotaRequest(t, db, "grok-pending-1", 1, 14, base.Add(10*time.Minute), "1", service.PurposeGrok)
	quotaRequest(t, db, "grok-pending-2", 2, 14, base.Add(11*time.Minute), "1", service.PurposeGrok)
	observeGrok(base.Add(45*time.Minute), "4")
	observeGrok(base.Add(95*time.Minute), "4")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(100*time.Minute)))

	observeGrok(base.Add(140*time.Minute), "100")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(141*time.Minute)))

	// Circuit breaker MUST protect students from being dumped +96 points.
	require.Equal(t, "4.00000000", quotaUsed(t, r, 1, base.Add(142*time.Minute), service.PurposeGrok).Used)
	require.Equal(t, "0.00000000", quotaUsed(t, r, 2, base.Add(142*time.Minute), service.PurposeGrok).Used)

	// Pending rows must transition to unmetered (points=0), preserving raw records.
	var unmeteredCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM coding_quota_requests WHERE account_id=14 AND state='unmetered' AND points=0`).Scan(&unmeteredCount))
	require.Equal(t, 2, unmeteredCount)

	// points_per_weight must remain untouched at 0.20 (NOT poisoned to ~4.5!).
	var rateAfter string
	require.NoError(t, db.QueryRow(`SELECT points_per_weight::text FROM coding_quota_meters WHERE account_id=14`).Scan(&rateAfter))
	require.Equal(t, "0.200000000000", rateAfter)

	// ListCodingMeterAnomalies must expose the spike-guard anomaly for UI & email alerting.
	anomalies, err := r.ListCodingMeterAnomalies(ctx)
	require.NoError(t, err)
	item, ok := anomalies[14]
	require.True(t, ok)
	require.Equal(t, service.SubscriptionSpikeGuardKind, item.Kind)
	require.Equal(t, "rate_explosion", item.Reason)
	require.Equal(t, "4.0000", item.BeforeUsed)
	require.Equal(t, "100.0000", item.AfterUsed)
	require.Equal(t, "96.0000", item.Delta)
	require.Equal(t, 2, item.PendingCount)

	// Verify OpenAI/Codex spike guard ALSO does NOT trigger a bogus Codex global reset candidate!
	quotaObserve(t, r, 10, base, end, "0")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(time.Second)))
	quotaRequest(t, db, "codex-base", 1, 10, base.Add(2*time.Minute), "20", service.PurposeOpenAI)
	quotaObserve(t, r, 10, base.Add(5*time.Minute), end, "4")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(6*time.Minute)))
	quotaRequest(t, db, "codex-pend", 1, 10, base.Add(10*time.Minute), "1", service.PurposeOpenAI)
	quotaObserve(t, r, 10, base.Add(140*time.Minute), end, "100")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(141*time.Minute)))

	var resetEvents int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM coding_quota_reset_events`).Scan(&resetEvents))
	require.Zero(t, resetEvents, "subscription spike guard must never create a Codex global reset event")
}

func TestCodingQuotaDBResyncMeterBaselineUnblocksNewPlan(t *testing.T) {
	db, r, base := quotaTestDB(t, `INSERT INTO accounts(id,name,platform,type,credentials) VALUES(14,'Grok Build','grok','oauth','{}');
INSERT INTO account_groups VALUES(14,1);`)
	ctx := context.Background()
	end := base.Add(7 * 24 * time.Hour)

	observeGrok := func(at time.Time, used string) {
		require.NoError(t, r.ObserveCodingQuota(ctx, service.OfficialQuotaObservation{
			AccountID:  14,
			Purpose:    service.PurposeGrok,
			ObservedAt: at,
			WindowEnd:  end,
			Used:       used,
			Source:     "grok_billing",
		}))
	}

	// Meter gets stuck at 100% with an anomaly and a poisoned rate.
	observeGrok(base, "0")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(time.Second)))
	quotaRequest(t, db, "old-plan-settled", 1, 14, base.Add(2*time.Minute), "10", service.PurposeGrok)
	observeGrok(base.Add(5*time.Minute), "4")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(6*time.Minute)))
	observeGrok(base.Add(20*time.Minute), "100")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(21*time.Minute)))

	beforeQuotas, err := r.ReadCodingQuotas(ctx, []int64{1}, base.Add(30*time.Minute))
	require.NoError(t, err)

	// Stale pre-reset pending request sits in the queue.
	quotaRequest(t, db, "stale-pre-resync", 2, 14, base.Add(25*time.Minute), "5", service.PurposeGrok)

	// Without baseline reset, new plan reading 1% would be ignored by the 100% high-water mark.
	// Admin confirms resync & baseline rebuild at base+30m.
	resyncAt := base.Add(30 * time.Minute)
	newEnd := end.Add(24 * time.Hour)
	resetRes, err := r.ResetCodingMeterBaseline(ctx, service.CodingMeterBaselineResetInput{
		AccountID:   14,
		Purpose:     service.PurposeGrok,
		UsedPercent: "0",
		WindowEnd:   &newEnd,
		Now:         resyncAt,
	})
	require.NoError(t, err)
	require.True(t, resetRes.MeterExisted)
	require.Equal(t, "100.00000000", resetRes.PreviousUsed)
	require.Equal(t, "0.00000000", resetRes.NewUsed)
	require.Equal(t, int64(1), resetRes.UnmeteredPending)

	// Anomaly must be cleared and personal clocks & historical usage preserved.
	anomalies, err := r.ListCodingMeterAnomalies(ctx)
	require.NoError(t, err)
	require.NotContains(t, anomalies, int64(14))

	afterResyncQuotas, err := r.ReadCodingQuotas(ctx, []int64{1}, resyncAt.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, beforeQuotas[0].Start, afterResyncQuotas[0].Start)
	require.Equal(t, beforeQuotas[0].End, afterResyncQuotas[0].End)
	require.Equal(t, "4.00000000", quotaUsed(t, r, 1, resyncAt.Add(time.Minute), service.PurposeGrok).Used)

	// New subscription traffic now settles cleanly from 0% -> 2% and calibrates a fresh rate!
	quotaRequest(t, db, "new-plan-req", 2, 14, resyncAt.Add(2*time.Minute), "4", service.PurposeGrok)
	require.NoError(t, r.ObserveCodingQuota(ctx, service.OfficialQuotaObservation{
		AccountID:  14,
		Purpose:    service.PurposeGrok,
		ObservedAt: resyncAt.Add(5 * time.Minute),
		WindowEnd:  newEnd,
		Used:       "2",
		Source:     "grok_billing",
	}))
	require.NoError(t, r.ReconcileCodingQuota(ctx, resyncAt.Add(6*time.Minute)))
	require.Equal(t, "2.00000000", quotaUsed(t, r, 2, resyncAt.Add(7*time.Minute), service.PurposeGrok).Used)

	var newRate string
	require.NoError(t, db.QueryRow(`SELECT points_per_weight::text FROM coding_quota_meters WHERE account_id=14`).Scan(&newRate))
	require.Equal(t, "0.500000000000", newRate)
}

func TestCodingQuotaDBSpikeAuditPreviewAndApply(t *testing.T) {
	db, r, base := quotaTestDB(t, `INSERT INTO accounts(id,name,platform,type,credentials) VALUES(14,'Grok Build','grok','oauth','{}');
INSERT INTO account_groups VALUES(14,1);`)
	ctx := context.Background()
	end := base.Add(7 * 24 * time.Hour)
	jumpAt := base.Add(140 * time.Minute)
	settledAt := jumpAt.Add(2 * time.Second)

	// Simulate legacy unguarded 4% -> 100% downgrade jump already settled onto user 1.
	for _, ob := range []struct {
		at   time.Time
		used string
	}{
		{base, "0"},
		{base.Add(10 * time.Minute), "4"},
		{base.Add(45 * time.Minute), "4"},
		{base.Add(95 * time.Minute), "4"},
		{jumpAt, "100"},
	} {
		require.NoError(t, r.ObserveCodingQuota(ctx, service.OfficialQuotaObservation{
			AccountID:  14,
			Purpose:    service.PurposeGrok,
			ObservedAt: ob.at,
			WindowEnd:  end,
			Used:       ob.used,
			Source:     "grok_billing",
		}))
	}
	_, err := db.Exec(`UPDATE coding_quota_observations SET processed=TRUE`)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO coding_quota_requests(request_id,api_key_id,user_id,purpose,account_id,started_at,completed_at,official_window_end,weight,points,state,updated_at)
 VALUES('base-1',1,1,'grok',14,$1,$2,$5,20,4,'settled',$3),
 ('spike-1',1,1,'grok',14,$3,$4,$5,1,48,'settled',$6),
 ('spike-2',1,1,'grok',14,$3,$4,$5,1,48,'settled',$6)`,
		base.Add(time.Minute), base.Add(2*time.Minute), base.Add(11*time.Minute), base.Add(15*time.Minute), end, settledAt)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO coding_quota_meters(account_id,purpose,window_end,observed_at,used,points_per_weight) VALUES(14,'grok',$1,$2,100,4.5454)`, end, jumpAt)
	require.NoError(t, err)

	require.Equal(t, "100.00000000", quotaUsed(t, r, 1, jumpAt.Add(time.Minute), service.PurposeGrok).Used)

	// 1. Read-only preview detects the spike episode cleanly.
	plan, digest, err := r.PreviewCodingQuotaAudit(ctx, 14, base.Add(-time.Minute), jumpAt.Add(time.Hour), quotaudit.ModeAll)
	require.NoError(t, err)
	require.Len(t, digest, 64)
	require.Len(t, plan.Episodes, 1)
	require.Equal(t, "96.00000000", plan.Episodes[0].Credit)
	require.Len(t, plan.Episodes[0].Entries, 2)

	var rawBefore string
	require.NoError(t, db.QueryRow(`SELECT json_agg(q ORDER BY id)::text FROM coding_quota_requests q`).Scan(&rawBefore))

	// 2. Apply appends immutable corrections and restores effective quota to 4.00000000.
	inserted, err := r.ApplyCodingQuotaAuditMode(ctx, plan, digest, "admin:1", "Ultra downgrade spike reconciliation", quotaudit.ModeAll)
	require.NoError(t, err)
	require.Equal(t, 2, inserted)
	require.Equal(t, "4.00000000", quotaUsed(t, r, 1, jumpAt.Add(time.Minute), service.PurposeGrok).Used)

	// Raw ledger rows remain 100% immutable.
	var rawAfter string
	require.NoError(t, db.QueryRow(`SELECT json_agg(q ORDER BY id)::text FROM coding_quota_requests q`).Scan(&rawAfter))
	require.Equal(t, rawBefore, rawAfter)

	// Corrected ID lookup recognizes both rows as already reconciled.
	ids := []int64{plan.Episodes[0].Entries[0].RequestID, plan.Episodes[0].Entries[1].RequestID}
	corrected, err := r.ListCorrectedCodingRequestIDs(ctx, ids)
	require.NoError(t, err)
	require.Len(t, corrected, 2)

	// Re-applying is idempotent (0 new rows).
	again, err := r.ApplyCodingQuotaAuditMode(ctx, plan, digest, "admin:1", "retry", quotaudit.ModeAll)
	require.NoError(t, err)
	require.Zero(t, again)
}

func TestCodingQuotaDBAuditIgnoresPostResyncAndCapacityExpansionTicks(t *testing.T) {
	db, r, base := quotaTestDB(t, `INSERT INTO accounts(id,name,platform,type,credentials) VALUES(14,'Grok Build','grok','oauth','{}');
INSERT INTO account_groups VALUES(14,1);`)
	ctx := context.Background()
	end := base.Add(7 * 24 * time.Hour)
	jumpAt := base.Add(140 * time.Minute)
	settledAt := jumpAt.Add(2 * time.Second)
	resyncAt := jumpAt.Add(4 * time.Hour)

	// 1. Legacy 4% -> 100% downgrade spike on account #14, sustained at 100%,
	// followed by ResetCodingMeterBaseline keeping the SAME window_end and normal
	// new-plan ticks 1% -> 2% -> 3%.
	for _, ob := range []struct {
		at   time.Time
		used string
	}{
		{base, "0"},
		{base.Add(10 * time.Minute), "4"},
		{base.Add(45 * time.Minute), "4"},
		{base.Add(95 * time.Minute), "4"},
		{jumpAt, "100"},
		{jumpAt.Add(time.Hour), "100"},
	} {
		require.NoError(t, r.ObserveCodingQuota(ctx, service.OfficialQuotaObservation{
			AccountID:  14,
			Purpose:    service.PurposeGrok,
			ObservedAt: ob.at,
			WindowEnd:  end,
			Used:       ob.used,
			Source:     "grok_billing",
		}))
	}
	_, err := db.Exec(`UPDATE coding_quota_observations SET processed=TRUE`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO coding_quota_requests(request_id,api_key_id,user_id,purpose,account_id,started_at,completed_at,official_window_end,weight,points,state,updated_at)
 VALUES('base-1',1,1,'grok',14,$1,$2,$5,20,4,'settled',$3),
 ('spike-1',1,1,'grok',14,$3,$4,$5,1,96,'settled',$6)`,
		base.Add(time.Minute), base.Add(2*time.Minute), base.Add(11*time.Minute), base.Add(15*time.Minute), end, settledAt)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO coding_quota_meters(account_id,purpose,window_end,observed_at,used,points_per_weight) VALUES(14,'grok',$1,$2,100,4.5454)`, end, jumpAt)
	require.NoError(t, err)

	// Admin resets meter baseline on the SAME window_end (Super $100 renewal).
	_, err = r.ResetCodingMeterBaseline(ctx, service.CodingMeterBaselineResetInput{
		AccountID:   14,
		Purpose:     service.PurposeGrok,
		UsedPercent: "0",
		WindowEnd:   &end,
		Now:         resyncAt,
	})
	require.NoError(t, err)

	// New plan consumes normally: 1% -> 2% -> 3% on the SAME window_end.
	require.NoError(t, r.ObserveCodingQuota(ctx, service.OfficialQuotaObservation{
		AccountID: 14, Purpose: service.PurposeGrok, ObservedAt: resyncAt.Add(30 * time.Minute), WindowEnd: end, Used: "1", Source: "grok_billing",
	}))
	require.NoError(t, r.ReconcileCodingQuota(ctx, resyncAt.Add(31*time.Minute)))
	quotaRequest(t, db, "post-resync-1", 2, 14, resyncAt.Add(40*time.Minute), "4", service.PurposeGrok)
	require.NoError(t, r.ObserveCodingQuota(ctx, service.OfficialQuotaObservation{
		AccountID: 14, Purpose: service.PurposeGrok, ObservedAt: resyncAt.Add(50 * time.Minute), WindowEnd: end, Used: "2", Source: "grok_billing",
	}))
	require.NoError(t, r.ReconcileCodingQuota(ctx, resyncAt.Add(51*time.Minute)))
	quotaRequest(t, db, "post-resync-2", 2, 14, resyncAt.Add(60*time.Minute), "4", service.PurposeGrok)
	require.NoError(t, r.ObserveCodingQuota(ctx, service.OfficialQuotaObservation{
		AccountID: 14, Purpose: service.PurposeGrok, ObservedAt: resyncAt.Add(70 * time.Minute), WindowEnd: end, Used: "3", Source: "grok_billing",
	}))
	require.NoError(t, r.ReconcileCodingQuota(ctx, resyncAt.Add(71*time.Minute)))

	// ModeAll must return ONLY the single 11-29 spike episode (96 pts) and 0 false recovery episodes.
	planAll, _, err := r.PreviewCodingQuotaAudit(ctx, 14, base.Add(-time.Minute), resyncAt.Add(2*time.Hour), quotaudit.ModeAll)
	require.NoError(t, err)
	require.Empty(t, planAll.Review)
	require.Len(t, planAll.Episodes, 1)
	require.Contains(t, planAll.Episodes[0].ID, "spike:")
	require.Equal(t, "96.00000000", planAll.Episodes[0].Credit)

	// Pure recovery mode must return 0 episodes because calibration_started_at segments the timeline.
	planRec, _, err := r.PreviewCodingQuotaAudit(ctx, 14, base.Add(-time.Minute), resyncAt.Add(2*time.Hour), quotaudit.ModeRecovery)
	require.NoError(t, err)
	require.Empty(t, planRec.Episodes)
	require.Empty(t, planRec.Review)

	// 2. Confirmed capacity expansion (31% -> 16% -> 17% on same window_end) must also yield 0 false recovery episodes.
	capAt := base.Add(4 * time.Minute)
	quotaObserve(t, r, 10, base, end, "30")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base))
	quotaRequest(t, db, "cap-old", 1, 10, base.Add(time.Minute), "2", service.PurposeOpenAI)
	quotaObserve(t, r, 10, base.Add(2*time.Minute), end, "31")
	require.NoError(t, r.ReconcileCodingQuota(ctx, base.Add(2*time.Minute)))
	quotaObserve(t, r, 10, capAt, end, "16")
	require.NoError(t, r.ReconcileCodingQuota(ctx, capAt))
	require.NoError(t, r.ConfirmCodingCapacityChange(ctx, CodingCapacityChange{
		ID:               "owner:capacity:audit-segment-test",
		AccountID:        10,
		Purpose:          service.PurposeOpenAI,
		BeforeObservedAt: base.Add(2 * time.Minute),
		EffectiveAt:      capAt,
		WindowEnd:        end,
		Before:           "31",
		After:            "16",
		Factor:           "2",
		Actor:            "owner",
		Note:             "confirmed 2x capacity expansion",
	}))
	quotaRequest(t, db, "cap-new", 1, 10, capAt.Add(time.Minute), "4", service.PurposeOpenAI)
	quotaObserve(t, r, 10, capAt.Add(2*time.Minute), end, "17")
	require.NoError(t, r.ReconcileCodingQuota(ctx, capAt.Add(2*time.Minute)))

	capPlan, _, err := r.PreviewCodingQuotaAudit(ctx, 10, base.Add(-time.Minute), capAt.Add(time.Hour), quotaudit.ModeAll)
	require.NoError(t, err)
	require.Empty(t, capPlan.Episodes)
	require.Empty(t, capPlan.Review)
}

