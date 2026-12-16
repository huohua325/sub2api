package repository

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestCodingQuotaDBAccountWeightNormalizesMixedTierPool(t *testing.T) {
	db, r, base := quotaTestDB(t, "")
	ctx := context.Background()
	end := base.Add(6 * 24 * time.Hour)

	// Account 10 stays at default weight 1.0 (e.g. Pro 100 anchor).
	// Account 20 is configured as Plus (0.2x Pro 100 baseline) from base.
	rec, err := r.AppendCodingAccountWeight(ctx, service.CodingAccountPointWeight{
		AccountID:   20,
		Purpose:     service.PurposeOpenAI,
		EffectiveAt: base,
		PointWeight: "0.2",
		Actor:       "admin:2",
		Note:        "Plus $20 tier scaled to 1/5 Pro 100 baseline",
	})
	require.NoError(t, err)
	require.Greater(t, rec.ID, int64(0))

	_, err = db.Exec(`INSERT INTO coding_quota_requests(request_id,api_key_id,user_id,purpose,account_id,started_at,completed_at,official_window_end,weight,points,estimated_points,state,metering_source)
 VALUES
  ('pro-req',1,1,'openai',10,$1,$1,$2,100,10,0,'settled','subscription'),
  ('plus-req',1,1,'openai',20,$1,$1,$2,100,25,0,'settled','subscription'),
  ('plus-pending',1,1,'openai',20,$1,$1,$2,20,0,10,'pending','subscription'),
  ('plus-fallback',1,1,'openai',20,$1,$1,NULL,0,3,0,'settled','api_fallback'),
  ('imported-row',1,1,'openai',NULL,$1,$1,NULL,0,1.5,0,'imported','subscription')`,
		base.Add(time.Minute), end)
	require.NoError(t, err)

	var beforeRaw string
	require.NoError(t, db.QueryRow(`SELECT jsonb_agg(to_jsonb(q) ORDER BY id)::text FROM coding_quota_requests q`).Scan(&beforeRaw))

	reading := quotaUsed(t, r, 1, base.Add(10*time.Minute), service.PurposeOpenAI)
	// Account 10: 10 * 1 = 10
	// Account 20: 25 * 0.2 (subscription) + 3 * 1 (api_fallback) = 8
	// Imported (NULL account): 1.5 * 1 = 1.5
	// Total used = 19.5; pending = 10 * 0.2 = 2
	require.Equal(t, "19.50000000", reading.Used)
	require.Equal(t, "2.00000000", reading.Pending)
	require.Equal(t, 1, reading.PendingCount)
	require.True(t, reading.Start.Equal(base))
	require.True(t, reading.End.Equal(base.Add(168*time.Hour)))

	byAcc := make(map[int64]service.CodingQuotaAccountReading, len(reading.Accounts))
	for _, item := range reading.Accounts {
		byAcc[item.AccountID] = item
	}
	require.Equal(t, "10.00000000", byAcc[10].Used)
	require.Equal(t, "8.00000000", byAcc[20].Used)
	require.Equal(t, "2.00000000", byAcc[20].Pending)

	var afterRaw string
	require.NoError(t, db.QueryRow(`SELECT jsonb_agg(to_jsonb(q) ORDER BY id)::text FROM coding_quota_requests q`).Scan(&afterRaw))
	require.Equal(t, beforeRaw, afterRaw, "weight projection must never rewrite raw ledger rows")
}

func TestCodingQuotaDBAccountWeightAppendOnlyHistoryDoesNotRewritePast(t *testing.T) {
	db, r, base := quotaTestDB(t, "")
	ctx := context.Background()
	end := base.Add(6 * 24 * time.Hour)

	t1 := base.Add(5 * time.Minute)
	t2 := base.Add(20 * time.Minute)

	_, err := r.AppendCodingAccountWeight(ctx, service.CodingAccountPointWeight{
		AccountID:   20,
		Purpose:     service.PurposeOpenAI,
		EffectiveAt: t1,
		PointWeight: "0.2",
		Actor:       "admin:2",
		Note:        "Initial Plus baseline weight",
	})
	require.NoError(t, err)

	// Requests across three stages: before t1 (default 1), [t1, t2) (0.2), >= t2 (1.0).
	_, err = db.Exec(`INSERT INTO coding_quota_requests(request_id,api_key_id,user_id,purpose,account_id,started_at,completed_at,official_window_end,weight,points,state)
 VALUES
  ('before-weight',1,1,'openai',20,$1,$1,$4,10,2,'settled'),
  ('during-plus',1,1,'openai',20,$2,$2,$4,100,20,'settled'),
  ('after-upgrade',1,1,'openai',20,$3,$3,$4,50,5,'settled')`,
		base.Add(time.Minute), t1.Add(time.Minute), t2.Add(time.Minute), end)
	require.NoError(t, err)

	_, err = r.AppendCodingAccountWeight(ctx, service.CodingAccountPointWeight{
		AccountID:   20,
		Purpose:     service.PurposeOpenAI,
		EffectiveAt: t2,
		PointWeight: "1",
		Actor:       "admin:2",
		Note:        "Upgraded account 20 from Plus to Pro 100",
	})
	require.NoError(t, err)

	// 2 * 1 + 20 * 0.2 + 5 * 1 = 2 + 4 + 5 = 11
	reading := quotaUsed(t, r, 1, t2.Add(5*time.Minute), service.PurposeOpenAI)
	require.Equal(t, "11.00000000", reading.Used)

	// Point-in-time query before t2 sees active weight 0.2; after t2 sees 1.0.
	currentBefore, err := r.ListCurrentCodingAccountWeights(ctx, t1.Add(2*time.Minute))
	require.NoError(t, err)
	require.Equal(t, "0.2", service.FormatCodingPointWeightText(currentBefore[20].PointWeight))

	currentAfter, err := r.ListCurrentCodingAccountWeights(ctx, t2.Add(2*time.Minute))
	require.NoError(t, err)
	require.Equal(t, "1", service.FormatCodingPointWeightText(currentAfter[20].PointWeight))

	history, err := r.ListCodingAccountWeights(ctx, 20, service.PurposeOpenAI, 10)
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.Equal(t, "1", service.FormatCodingPointWeightText(history[0].PointWeight))
	require.Equal(t, "0.2", service.FormatCodingPointWeightText(history[1].PointWeight))

	// Append-only trigger forbids UPDATE and DELETE.
	_, err = db.Exec(`UPDATE coding_quota_account_weights SET point_weight=0.5 WHERE account_id=20`)
	require.Error(t, err)
	_, err = db.Exec(`DELETE FROM coding_quota_account_weights WHERE account_id=20`)
	require.Error(t, err)
}

func TestCodingQuotaDBAccountWeightCompoundsWithCapacityAndCorrections(t *testing.T) {
	db, r, base := quotaTestDB(t, "")
	ctx := context.Background()
	end := base.Add(6 * 24 * time.Hour)

	_, err := r.AppendCodingAccountWeight(ctx, service.CodingAccountPointWeight{
		AccountID:   20,
		Purpose:     service.PurposeOpenAI,
		EffectiveAt: base,
		PointWeight: "0.2",
		Actor:       "admin:2",
		Note:        "Plus baseline weight",
	})
	require.NoError(t, err)

	seedCapacityProjectionEvent(t, db, "double-20", 20, base.Add(10*time.Minute), end, "2", "0.5")

	_, err = db.Exec(`INSERT INTO coding_quota_requests(request_id,api_key_id,user_id,purpose,account_id,started_at,completed_at,official_window_end,weight,points,state)
 VALUES
  ('pre-exp-keep',1,1,'openai',20,$1,$1,$3,30,15,'settled'),
  ('pre-exp-refund',1,1,'openai',20,$1,$1,$3,40,20,'settled'),
  ('post-exp',1,1,'openai',20,$2,$2,$3,20,10,'settled')`,
		base.Add(time.Minute), base.Add(12*time.Minute), end)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO coding_quota_reconciliations(id,algorithm,account_id,plan_digest,actor,note,evidence)
 VALUES('rec-weight','same-window-recovery-v1',20,repeat('b',64),'admin:2','evidence','{}');
 INSERT INTO coding_quota_corrections(reconciliation_id,request_row_id,before_points,delta)
 SELECT 'rec-weight',id,20,-20 FROM coding_quota_requests WHERE request_id='pre-exp-refund'`)
	require.NoError(t, err)

	// pre-exp-keep: 15 * 0.2 / 2 = 1.5
	// pre-exp-refund: (20 - 20) * 0.2 / 2 = 0
	// post-exp: 10 * 0.2 / 1 = 2.0
	// total used = 3.5; correction summary = -20 * 0.2 / 2 = -2.0
	reading := quotaUsed(t, r, 1, base.Add(15*time.Minute), service.PurposeOpenAI)
	require.Equal(t, "3.50000000", reading.Used)

	summaries, err := r.ReadCodingReservationSummaries(ctx, []int64{1}, base.Add(15*time.Minute))
	require.NoError(t, err)
	found := false
	for _, s := range summaries {
		if s.Purpose == service.PurposeOpenAI {
			found = true
			require.Equal(t, "-2.00000000", s.Corrections)
			require.Equal(t, "3.50000000", s.Settled)
		}
	}
	require.True(t, found)
}

func TestCodingQuotaDBAccountWeightAdmissionAndReservations(t *testing.T) {
	db, r, base := quotaTestDB(t, "")
	ctx := context.Background()
	end := base.Add(6 * 24 * time.Hour)
	now := base.Add(15 * time.Minute)

	_, err := r.AppendCodingAccountWeight(ctx, service.CodingAccountPointWeight{
		AccountID:   20,
		Purpose:     service.PurposeOpenAI,
		EffectiveAt: base,
		PointWeight: "0.2",
		Actor:       "admin:2",
		Note:        "Plus baseline weight",
	})
	require.NoError(t, err)

	// Account 20 raw rate is 0.5 raw-% per dollar, 1 settled sample (MinSamples=1).
	_, err = db.Exec(`INSERT INTO coding_quota_meters(account_id,purpose,window_end,observed_at,used,points_per_weight,calibration_started_at)
 VALUES(20,'openai',$1,$2,60,0.5,$3)`, end, now, base)
	require.NoError(t, err)

	// Existing settled charge: 130 raw % on Plus -> 26 normalized personal points.
	_, err = db.Exec(`INSERT INTO coding_quota_requests(request_id,api_key_id,user_id,purpose,account_id,started_at,completed_at,official_window_end,weight,points,state)
 VALUES('settled-plus',1,1,'openai',20,$1,$1,$2,260,130,'settled')`, base.Add(time.Minute), end)
	require.NoError(t, err)

	// Existing active in-flight reservation: 50 raw % on Plus -> 10 normalized personal points.
	_, err = db.Exec(`INSERT INTO coding_quota_reservations(id,user_id,api_key_id,account_id,purpose,model,mode,state,admission_mode,reason,estimated_points,rate,sample_count,reliable,would_allow,started_at,heartbeat_at,expires_at)
 VALUES('inflight-plus',1,1,20,'openai','gpt-6.2-sol','enforce','sent','normal','within_budget',50,0.5,20,true,true,$1,$2,$2::timestamptz+interval '1 hour')`,
		base.Add(2*time.Minute), now)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO coding_quota_reservation_events(reservation_id,state,reason,created_at) VALUES('inflight-plus','reserved','within_budget',$1)`,
		base.Add(2*time.Minute))
	require.NoError(t, err)

	// Summary reports normalized reserved = 10.00000000 and settled = 26.00000000.
	summaries, err := r.ReadCodingReservationSummaries(ctx, []int64{1}, now)
	require.NoError(t, err)
	for _, s := range summaries {
		if s.Purpose == service.PurposeOpenAI {
			require.Equal(t, "10.00000000", s.Reserved)
			require.Equal(t, "26.00000000", s.Settled)
		}
	}

	// New request on account 20 with Weight=10 -> raw estimate 5, normalized amount = 5 * 0.2 = 1.0.
	// 26 + 10 + 1 = 37 <= 40 -> allowed in normal mode.
	res, err := r.ReserveCodingQuota(ctx, service.CodingReservationInput{
		ID:         "plus-admission-ok",
		UserID:     1,
		APIKeyID:   2,
		AccountID:  20,
		Purpose:    service.PurposeOpenAI,
		Mode:       "enforce",
		Limit:      "40",
		Weight:     "10",
		StartedAt:  now,
		Now:        now,
		MinSamples: 1,
	})
	require.NoError(t, err)
	require.Equal(t, "normal", res.AdmissionMode)
	require.Equal(t, "within_budget", res.Reason)

	// Verify API fallback admission usage also sees normalized reserved points (10 + 1 = 11).
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	fallbackUsage, err := readAPIFallbackAdmissionUsage(ctx, tx, 1, service.PurposeOpenAI, now, now)
	require.NoError(t, err)
	require.Equal(t, "26.00000000", fallbackUsage.Used)
	require.Equal(t, "11.00000000", fallbackUsage.Reserved)
	require.NoError(t, tx.Rollback())

	// A huge request with Weight=50 -> raw estimate 25, normalized amount 5.
	// 26 + 11 + 5 = 42 > 40 -> falls back to single mode (busy in enforce because active > 0).
	_, err = r.ReserveCodingQuota(ctx, service.CodingReservationInput{
		ID:         "plus-admission-over",
		UserID:     1,
		APIKeyID:   2,
		AccountID:  20,
		Purpose:    service.PurposeOpenAI,
		Mode:       "enforce",
		Limit:      "40",
		Weight:     "50",
		StartedAt:  now,
		Now:        now,
		MinSamples: 1,
	})
	require.ErrorIs(t, err, service.ErrCodingQuotaBusy)
}

func TestCodingQuotaDBAccountWeightUpgradeAndRestartPreservesWeights(t *testing.T) {
	db, r, base := quotaTestDB(t, "")
	ctx := context.Background()
	end := base.Add(6 * 24 * time.Hour)

	saved, err := r.AppendCodingAccountWeight(ctx, service.CodingAccountPointWeight{
		AccountID:   20,
		Purpose:     service.PurposeOpenAI,
		EffectiveAt: base,
		PointWeight: "0.2",
		Actor:       "admin:2",
		Note:        "Plus tier baseline",
	})
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO coding_quota_requests(request_id,api_key_id,user_id,purpose,account_id,started_at,completed_at,official_window_end,weight,points,state)
 VALUES('persist-plus',1,1,'openai',20,$1,$1,$2,50,25,'settled')`, base.Add(time.Minute), end)
	require.NoError(t, err)

	before := quotaUsed(t, r, 1, base.Add(5*time.Minute), service.PurposeOpenAI)
	require.Equal(t, "5.00000000", before.Used)

	// Replaying 274_coding_quota_account_weights.sql across restart must be a no-op
	// and preserve existing weights and projected usage.
	const name = "274_coding_quota_account_weights.sql"
	raw, err := migrations.FS.ReadFile(name)
	require.NoError(t, err)
	upgrade := fstest.MapFS{name: &fstest.MapFile{Data: raw}}

	var schema string
	require.NoError(t, db.QueryRow(`SELECT current_schema()`).Scan(&schema))
	reopened, err := sql.Open("postgres", os.Getenv("SUB2API_QUOTA_TEST_DSN")+" search_path="+schema)
	require.NoError(t, err)
	defer func() { require.NoError(t, reopened.Close()) }()

	require.NoError(t, applyMigrationsFS(ctx, reopened, upgrade))
	fresh := NewUsageMonitorRepository(reopened)

	after := quotaUsed(t, fresh, 1, base.Add(5*time.Minute), service.PurposeOpenAI)
	require.Equal(t, before, after)

	history, err := fresh.ListCodingAccountWeights(ctx, 20, service.PurposeOpenAI, 10)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, saved.ID, history[0].ID)

	var applications int
	require.NoError(t, reopened.QueryRow(`SELECT count(*) FROM schema_migrations WHERE filename=$1`, name).Scan(&applications))
	require.Equal(t, 1, applications)
}
