package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestCodingQuotaDBIsolatedGroupSplitsLedgerResetsAndReservations(t *testing.T) {
	db, r, base := quotaTestDB(t, "")
	ctx := context.Background()

	_, err := db.Exec(`
ALTER TABLE users ADD COLUMN role text NOT NULL DEFAULT 'user';
UPDATE users SET role='admin' WHERE id=2;
ALTER TABLE groups ADD COLUMN name text NOT NULL DEFAULT 'Codex';
ALTER TABLE groups ADD COLUMN platform text NOT NULL DEFAULT 'openai';
ALTER TABLE groups ADD COLUMN is_exclusive boolean NOT NULL DEFAULT FALSE;
ALTER TABLE groups ADD COLUMN status text NOT NULL DEFAULT 'active';
INSERT INTO groups(id, usage_kind, name, platform, is_exclusive, status)
VALUES (19, 'coding', 'Codex Plus (Preview)', 'openai', TRUE, 'active');
INSERT INTO api_keys(id, user_id, group_id) VALUES
  (101, 1, 1),
  (102, 1, 19),
  (201, 2, 1);
INSERT INTO user_allowed_groups(user_id, group_id) VALUES (1, 19);`)
	require.NoError(t, err)

	// Enable isolated coding quota for group #19 (leaving group #1 shared).
	updated, err := r.SetIsolatedCodingGroup(ctx, 19, true)
	require.NoError(t, err)
	require.Equal(t, int64(19), updated.GroupID)
	require.Equal(t, service.PurposeOpenAI, updated.Purpose)
	require.True(t, updated.Enabled)

	// One key billed in the shared group before moving to Plus. The historical
	// Plus bill has request-time evidence; the other legacy charge has none.
	gid19 := int64(19)
	_, err = db.Exec(`
INSERT INTO coding_quota_requests(request_id,api_key_id,user_id,purpose,account_id,quota_group_id,started_at,completed_at,weight,points,state)
VALUES
  ('shared-1', 102, 1, 'openai', 10, NULL, $1, $1, 1, 10, 'settled'),
  ('shared-missing-log', 102, 1, 'openai', 10, NULL, $1, $1, 1, 2, 'settled'),
  ('plus-legacy-key', 102, 1, 'openai', 20, NULL, $1, $1, 1, 35, 'settled'),
  ('plus-explicit', 102, 1, 'openai', 20, 19, $1, $1, 1, 80, 'settled')`,
		base.Add(time.Minute))
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO usage_logs(request_id,api_key_id,user_id,group_id,created_at)
VALUES ('shared-1',102,1,1,$1), ('plus-legacy-key',102,1,19,$1), ('plus-explicit',102,1,1,$1)`, base.Add(time.Minute))
	require.NoError(t, err)

	// Verify user 1 gets isolated group #19 reading (35 + 80 = 115, > 100!) AND separate shared openai (12).
	readings, err := r.ReadCodingQuotas(ctx, []int64{1, 2}, base.Add(time.Hour))
	require.NoError(t, err)
	findReading := func(userID int64, purpose string, groupID int64) *service.CodingQuotaReading {
		for i := range readings {
			if readings[i].UserID == userID && readings[i].Purpose == purpose && readings[i].GroupID == groupID {
				return &readings[i]
			}
		}
		return nil
	}
	u1Shared := findReading(1, service.PurposeOpenAI, 0)
	require.NotNil(t, u1Shared)
	require.Equal(t, "12.00000000", u1Shared.Used)

	u1Plus := findReading(1, service.PurposeOpenAI, 19)
	require.NotNil(t, u1Plus)
	require.Equal(t, "Codex Plus (Preview)", u1Plus.GroupName)
	require.Equal(t, "115.00000000", u1Plus.Used)
	require.Equal(t, u1Shared.Start, u1Plus.Start)
	require.Equal(t, u1Shared.End, u1Plus.End)

	_, err = db.Exec(`UPDATE api_keys SET group_id=1 WHERE id=102`)
	require.NoError(t, err)
	readingsAfterRebind, err := r.ReadCodingQuotas(ctx, []int64{1, 2}, base.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, readings, readingsAfterRebind)

	// User 2 is admin so user 2 also sees group #19 (with 0 used); add an uninvited ordinary user 3 to prove isolation.
	_, err = db.Exec(`INSERT INTO users(id, created_at, role) VALUES (3, NOW()-INTERVAL '1 day', 'user')`)
	require.NoError(t, err)
	u3Readings, err := r.ReadCodingQuotas(ctx, []int64{3}, base.Add(time.Hour))
	require.NoError(t, err)
	for _, row := range u3Readings {
		require.NotEqual(t, int64(19), row.GroupID, "unauthorized ordinary user must not see exclusive isolated group")
	}

	// Reset ONLY group #19 for user 1; shared Codex (12 points) must remain completely untouched!
	resetID := uuid.NewString()
	ev, err := r.ResetPersonalQuota(ctx, service.PersonalQuotaResetInput{
		ID:          resetID,
		ActorUserID: 2,
		UserID:      1,
		Purpose:     service.PurposeOpenAI,
		GroupID:     &gid19,
		PeriodEnd:   u1Plus.End,
		Note:        "Reset Plus preview pool only",
		Confirm:     true,
	})
	require.NoError(t, err)
	require.NotNil(t, ev.GroupID)
	require.Equal(t, int64(19), *ev.GroupID)
	require.Equal(t, "Codex Plus (Preview)", ev.GroupName)

	// Verify personal_quota_reset_scopes is append-only.
	_, err = db.Exec(`DELETE FROM personal_quota_reset_scopes WHERE reset_id=$1`, resetID)
	require.Error(t, err)

	// After resetting group #19: Plus = 0, shared Codex = STILL 12!
	afterReset, err := r.ReadCodingQuotas(ctx, []int64{1}, quotaDBNow(t, db))
	require.NoError(t, err)
	for _, row := range afterReset {
		if row.Purpose == service.PurposeOpenAI && row.GroupID == 0 {
			require.Equal(t, "12.00000000", row.Used)
		}
		if row.Purpose == service.PurposeOpenAI && row.GroupID == 19 {
			require.Equal(t, "0", row.Used)
		}
	}

	// Verify resetting shared Codex does not touch new Plus charges.
	_, err = db.Exec(`INSERT INTO coding_quota_requests(request_id,api_key_id,user_id,purpose,account_id,quota_group_id,started_at,completed_at,weight,points,state)
 VALUES('plus-after-reset', 102, 1, 'openai', 20, 19, $1, $1, 1, 7, 'settled')`, base.Add(2*time.Hour))
	require.NoError(t, err)

	sharedResetID := uuid.NewString()
	sharedEv, err := r.ResetPersonalQuota(ctx, service.PersonalQuotaResetInput{
		ID:          sharedResetID,
		ActorUserID: 2,
		UserID:      1,
		Purpose:     service.PurposeOpenAI,
		PeriodEnd:   u1Shared.End,
		Note:        "Reset shared Codex only",
		Confirm:     true,
	})
	require.NoError(t, err)
	require.Nil(t, sharedEv.GroupID)

	now := quotaDBNow(t, db)
	afterSharedReset, err := r.ReadCodingQuotas(ctx, []int64{1}, now)
	require.NoError(t, err)
	for _, row := range afterSharedReset {
		if row.Purpose == service.PurposeOpenAI && row.GroupID == 0 {
			require.Equal(t, "0", row.Used)
		}
		if row.Purpose == service.PurposeOpenAI && row.GroupID == 19 {
			require.Equal(t, "7.00000000", row.Used)
		}
	}

	// Verify reservations isolate active holds and limits per pool (>100 limit on Plus!).
	resPlus, err := r.ReserveCodingQuota(ctx, service.CodingReservationInput{
		ID:           uuid.NewString(),
		UserID:       1,
		APIKeyID:     102,
		AccountID:    20,
		QuotaGroupID: 19,
		Purpose:      service.PurposeOpenAI,
		Model:        "gpt-6.3-astra",
		Mode:         "enforce",
		Limit:        "150",
		Weight:       "1",
		StartedAt:    now,
		Now:          now,
	})
	require.NoError(t, err)
	require.NotNil(t, resPlus.QuotaGroupID)
	require.Equal(t, int64(19), *resPlus.QuotaGroupID)

	// Shared Codex still allows single reservation concurrently because group #19's active hold is isolated!
	resShared, err := r.ReserveCodingQuota(ctx, service.CodingReservationInput{
		ID:           uuid.NewString(),
		UserID:       1,
		APIKeyID:     101,
		AccountID:    10,
		QuotaGroupID: 0,
		Purpose:      service.PurposeOpenAI,
		Model:        "gpt-6.3-astra",
		Mode:         "enforce",
		Limit:        "50",
		Weight:       "1",
		StartedAt:    now,
		Now:          now,
	})
	require.NoError(t, err)
	require.Nil(t, resShared.QuotaGroupID)

	// Verify ListCodingReservations filters group:19 vs shared openai cleanly.
	plusPage, err := r.ListCodingReservations(ctx, service.CodingReservationQuery{UserID: 1, Purpose: "group:19", Limit: 20})
	require.NoError(t, err)
	require.Len(t, plusPage.Items, 1)
	require.Equal(t, resPlus.ID, plusPage.Items[0].ID)

	sharedPage, err := r.ListCodingReservations(ctx, service.CodingReservationQuery{UserID: 1, Purpose: "openai", Limit: 20})
	require.NoError(t, err)
	require.Len(t, sharedPage.Items, 1)
	require.Equal(t, resShared.ID, sharedPage.Items[0].ID)

	// Verify reservation summary distinguishes shared vs group #19.
	summaries, err := r.ReadCodingReservationSummariesForReadings(ctx, afterSharedReset, now)
	require.NoError(t, err)
	var sawShared, sawPlus bool
	for _, s := range summaries {
		if s.Purpose == service.PurposeOpenAI && s.GroupID == 0 {
			sawShared = true
			require.Equal(t, 1, s.Active)
		}
		if s.Purpose == service.PurposeOpenAI && s.GroupID == 19 {
			sawPlus = true
			require.Equal(t, 1, s.Active)
		}
	}
	require.True(t, sawShared && sawPlus)

	// Verify raw ledger rows were never modified or deleted.
	var rawTotal string
	require.NoError(t, db.QueryRow(`SELECT SUM(points)::text FROM coding_quota_requests WHERE user_id=1`).Scan(&rawTotal))
	require.Equal(t, "134.00000000", rawTotal)

	// Settle a shared reservation after rebinding its key to Plus, and settle a
	// request without a reservation using its group captured during the call.
	_, err = db.Exec(`UPDATE api_keys SET group_id=19 WHERE id=101`)
	require.NoError(t, err)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	for _, tc := range []struct {
		requestID     string
		keyID         int64
		groupID       int64
		reservationID string
		wantGroup     int64
	}{
		{"in-flight-shared", 101, 1, resShared.ID, 0},
		{"in-flight-plus", 102, 19, resPlus.ID, 19},
		{"no-reservation-shared", 101, 1, "", 0},
		{"no-reservation-plus", 102, 19, "", 19},
	} {
		err = recordCodingQuotaCharge(ctx, tx, &service.UsageBillingCommand{
			RequestID: tc.requestID, APIKeyID: tc.keyID, UserID: 1, CodingReservationID: tc.reservationID,
			CodingQuota: &service.CodingQuotaCharge{AccountID: 10, Purpose: service.PurposeOpenAI, RequestGroupID: tc.groupID,
				Weight: "1", StartedAt: now, CompletedAt: now},
		})
		require.NoError(t, err, tc.requestID)
		var groupID int64
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT COALESCE(quota_group_id,0) FROM coding_quota_requests WHERE request_id=$1`, tc.requestID).Scan(&groupID))
		require.Equal(t, tc.wantGroup, groupID, tc.requestID)
	}
}
