package repository

import (
	"context"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

// The joined epochs must price every request exactly like the per-row helpers,
// and a single-pool read must equal the same pool in the full reading.
func TestCodingQuotaDBPoolReadMatchesFullLedger(t *testing.T) {
	db, r, base := quotaTestDB(t, "")
	ctx := context.Background()
	now := base.Add(40 * time.Hour)
	_, err := db.Exec(`INSERT INTO groups(id,usage_kind) VALUES(19,'coding');
 INSERT INTO coding_quota_isolated_groups(group_id,purpose,enabled) VALUES(19,'openai',TRUE);
 INSERT INTO user_allowed_groups VALUES(1,19)`)
	require.NoError(t, err)
	// Two expansions per account, including one on an exact request start.
	_, err = db.Exec(`INSERT INTO coding_quota_capacity_events(id,account_id,purpose,effective_at,before_observed_at,window_end,before_used,after_used,capacity_factor,previous_rate,actor,note)
 SELECT 'cap-'||a||'-'||h,a,'openai',$1::timestamptz+h*INTERVAL '1 hour',$1::timestamptz+(h-1)*INTERVAL '1 hour',$1::timestamptz+INTERVAL '5 days',40,20,f,0.7,'test','test'
 FROM (VALUES(10,10,2.0),(10,20,1.3),(20,15,4.0),(20,90,3.0)) v(a,h,f)`, base)
	require.NoError(t, err)
	// Includes two weights with the same effective time: the later id wins.
	_, err = db.Exec(`INSERT INTO coding_quota_account_weights(account_id,purpose,effective_at,point_weight,actor,note)
 SELECT a,'openai',$1::timestamptz+h*INTERVAL '1 hour',w,'test','test'
 FROM (VALUES(10,5,0.5),(10,25,0.25),(10,25,0.75),(20,12,0.2),(20,90,0.9)) v(a,h,w)`, base)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO coding_quota_meters(account_id,purpose,window_end,observed_at,used,points_per_weight,calibration_started_at)
 VALUES(10,'openai',$1::timestamptz+INTERVAL '5 days',$1::timestamptz+INTERVAL '30 hours',30,0.4,$1::timestamptz+INTERVAL '20 hours')`, base)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO coding_quota_requests(request_id,api_key_id,user_id,purpose,account_id,quota_group_id,started_at,completed_at,official_window_end,weight,points,estimated_points,state,metering_source)
 SELECT 'r'||g,1,1+g%2,CASE WHEN g%11=0 THEN 'grok' ELSE 'openai' END,CASE WHEN g%3=0 THEN 20 ELSE 10 END,
 CASE WHEN g%7=0 THEN 19 END,$1::timestamptz+g*INTERVAL '6 minutes',$1::timestamptz+g*INTERVAL '6 minutes',
 $1::timestamptz+INTERVAL '5 days',0.1+g%5,CASE WHEN g%4=0 THEN 0 ELSE 0.01*(1+g%13) END,0.03*(g%6),
 CASE WHEN g%4=0 THEN 'unmetered' ELSE 'settled' END,'subscription' FROM generate_series(1,399) g`, base)
	require.NoError(t, err)

	var compared, scaled, mismatched int
	require.NoError(t, db.QueryRow(`WITH RECURSIVE `+codingCapacityCTE("$1::timestamptz")+`, `+codingProjectionEpochsCTE("$1::timestamptz")+`, priced AS (
 SELECT q.id,`+codingRequestCapacityFactorSQL("q")+` f0,`+codingRequestPointWeightSQL("q", "$1::timestamptz")+` w0,
 `+codingJoinedCapacityFactorSQL+` f1,`+codingJoinedPointWeightSQL+` w1 FROM coding_quota_requests q`+codingProjectionEpochsJoinSQL("q")+`)
 SELECT COUNT(*),COUNT(*) FILTER(WHERE f0<>1 AND w0<>1),COUNT(*) FILTER(WHERE f0<>f1 OR w0<>w1) FROM priced`, now).Scan(&compared, &scaled, &mismatched))
	require.Equal(t, 399, compared, "each request must join at most one capacity and one weight epoch")
	require.Positive(t, scaled)
	require.Zero(t, mismatched)

	full, err := r.ReadCodingQuotas(ctx, []int64{1, 2}, now)
	require.NoError(t, err)
	pools := map[int64]bool{}
	for _, want := range full {
		got, err := r.ReadCodingQuotaPool(ctx, want.UserID, want.Purpose, want.GroupID, now)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Equal(t, want, *got)
		if want.Used != "0" {
			pools[want.GroupID] = true
		}
	}
	require.Len(t, pools, 2, "both the shared and the isolated pool must be compared")
	missing, err := r.ReadCodingQuotaPool(ctx, 1, service.PurposeOpenAI, 404, now)
	require.NoError(t, err)
	require.Nil(t, missing, "an unknown isolated pool must not fall back to the shared pool")
}

func TestCodingQuotaDBOpenWorkIndexes(t *testing.T) {
	db, _, _ := quotaTestDB(t, "")
	const name = "276_coding_quota_open_work_indexes_notx.sql"
	valid := func() (n int) {
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid
 WHERE i.indisvalid AND c.relnamespace=current_schema()::regnamespace
 AND c.relname IN('coding_quota_reservations_open','coding_quota_reservations_lease','coding_quota_billing_tasks_open')`).Scan(&n))
		return n
	}
	require.Equal(t, 3, valid())
	// An interrupted deployment repeats the file without its migration record.
	_, err := db.Exec(`DELETE FROM schema_migrations WHERE filename=$1`, name)
	require.NoError(t, err)
	data, err := migrations.FS.ReadFile(name)
	require.NoError(t, err)
	require.NoError(t, applyMigrationsFS(context.Background(), db, fstest.MapFS{name: &fstest.MapFile{Data: data}}))
	require.Equal(t, 3, valid())
}

func TestCodingQuotaDBHealthCountsOnlyStuckWork(t *testing.T) {
	db, r, _ := quotaTestDB(t, "")
	ctx := context.Background()
	now := quotaDBNow(t, db)
	q := service.CodingQuotaHealthQuery{PendingBefore: now.Add(-10 * time.Minute), UnresolvedSince: now.Add(-24 * time.Hour), ObservedBefore: now.Add(-time.Hour)}
	empty, err := r.ReadCodingQuotaHealth(ctx, q)
	require.NoError(t, err)
	require.Zero(t, empty)

	_, err = db.Exec(`INSERT INTO coding_quota_reservations(id,user_id,api_key_id,account_id,purpose,model,mode,state,admission_mode,reason,reliable,would_allow,started_at,heartbeat_at,expires_at)
 SELECT id,1,1,10,'openai','m','shadow',state,'single','x',FALSE,TRUE,$1::timestamptz-age,$1,$1
 FROM (VALUES('a','unresolved',INTERVAL '1 hour'),('b','unresolved',INTERVAL '3 days'),('c','captured',INTERVAL '1 hour'),('d','handoff',INTERVAL '1 hour')) v(id,state,age)`, now)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO coding_quota_billing_tasks(reservation_id,request_id,api_key_id,fingerprint,command,state,attempts,created_at)
 SELECT 'd',id,1,'f','{}',state,n,$1::timestamptz-age
 FROM (VALUES('old','pending',7,INTERVAL '1 hour'),('new','pending',1,INTERVAL '1 minute'),('done','applied',9,INTERVAL '1 day'),('bad','failed',1,INTERVAL '2 days')) v(id,state,n,age)`, now)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts(id,name,platform,schedulable) VALUES(30,'paused','openai',FALSE);
 INSERT INTO coding_quota_meters(account_id,purpose,window_end,observed_at,used)
 SELECT id,'openai',NOW(),NOW()-age,1 FROM (VALUES(10,INTERVAL '2 hours'),(20,INTERVAL '5 minutes'),(30,INTERVAL '2 days')) v(id,age)`)
	require.NoError(t, err)

	got, err := r.ReadCodingQuotaHealth(ctx, q)
	require.NoError(t, err)
	require.Equal(t, 1, got.OverdueTasks)
	require.Equal(t, 7, got.MaxAttempts)
	require.WithinDuration(t, now.Add(-time.Hour), got.OldestTask, time.Second)
	require.Equal(t, 1, got.FailedTasks)
	require.Equal(t, 1, got.Unresolved)
	require.Len(t, got.StaleMeters, 1)
	require.Equal(t, int64(10), got.StaleMeters[0].AccountID)
}
