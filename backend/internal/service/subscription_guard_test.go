package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/quotaudit"
	"github.com/stretchr/testify/require"
)

func TestEvaluateGrokSubscriptionGuardLifecycle(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	limit200 := 20000.0
	limitZero := 0.0
	used4 := 4.0
	used100 := 100.0

	// 1. Healthy Ultra paid tier establishes continuity watermark without alerting.
	state, downgraded, shouldAlert := EvaluateGrokSubscriptionGuard(SubscriptionGuardState{}, "supergrok_heavy", &limit200, &used4, t0)
	require.False(t, downgraded)
	require.False(t, shouldAlert)
	require.Equal(t, "supergrok_heavy", state.LastPaidTier)
	require.Equal(t, "supergrok_heavy", state.CurrentTier)
	require.Equal(t, 20000.0, state.PreviousMonthlyLimitCent)
	require.Nil(t, state.ToSubscriptionAlert())

	// 2. Downgrade to Free triggers downgrade + immediate email alert.
	state2, downgraded, shouldAlert := EvaluateGrokSubscriptionGuard(state, "free", &limitZero, &used100, t0.Add(time.Hour))
	require.True(t, downgraded)
	require.True(t, shouldAlert)
	require.Equal(t, "supergrok_heavy", state2.LastPaidTier)
	require.Equal(t, "free", state2.CurrentTier)
	require.Contains(t, state2.DowngradeReason, "supergrok_heavy -> free")
	require.NotNil(t, state2.ToSubscriptionAlert())

	// 3. Re-evaluating 1 hour later keeps alert state but respects 6h email cooldown.
	state3, downgraded, shouldAlert := EvaluateGrokSubscriptionGuard(state2, "free", &limitZero, &used100, t0.Add(2*time.Hour))
	require.True(t, downgraded)
	require.False(t, shouldAlert)
	require.Equal(t, state2.DowngradedAt, state3.DowngradedAt)

	// 4. After 6h cooldown expires, another alert is permitted.
	state4, downgraded, shouldAlert := EvaluateGrokSubscriptionGuard(state3, "free", &limitZero, &used100, t0.Add(7*time.Hour))
	require.True(t, downgraded)
	require.True(t, shouldAlert)

	// 5. Renewing to Super $100 (supergrok_plus) clears downgrade alert and updates LastPaidTier.
	limit100 := 10000.0
	used0 := 0.0
	state5, downgraded, shouldAlert := EvaluateGrokSubscriptionGuard(state4, "supergrok_plus", &limit100, &used0, t0.Add(8*time.Hour))
	require.False(t, downgraded)
	require.False(t, shouldAlert)
	require.Equal(t, "supergrok_plus", state5.LastPaidTier)
	require.Equal(t, "supergrok_plus", state5.CurrentTier)
	require.Nil(t, state5.ToSubscriptionAlert())

	// 6. Limit dropping to 0 at 100% usage even before JWT tier changes also raises downgrade alert.
	state6, downgraded, shouldAlert := EvaluateGrokSubscriptionGuard(state, "", &limitZero, &used100, t0.Add(2*time.Hour))
	require.True(t, downgraded)
	require.True(t, shouldAlert)
	require.Equal(t, "billing_limit_dropped_to_zero", state6.DowngradeReason)
}

func TestGrok429RefreshGateCooldown(t *testing.T) {
	gate := &grok429RefreshGate{}
	t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	require.True(t, gate.Allow(14, t0))
	require.False(t, gate.Allow(14, t0.Add(5*time.Minute)))
	require.True(t, gate.Allow(15, t0.Add(5*time.Minute)))
	require.True(t, gate.Allow(14, t0.Add(grok429TokenRefreshCooldown)))
}

type guardTestAccountRepo struct {
	AccountRepository
	accounts       map[int64]*Account
	extraUpdates   map[int64]map[string]any
	clearedRLIDs   []int64
	updatedCredIDs []int64
}

func (r *guardTestAccountRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	return r.accounts[id], nil
}

func (r *guardTestAccountRepo) UpdateCredentials(_ context.Context, id int64, creds map[string]any) error {
	r.updatedCredIDs = append(r.updatedCredIDs, id)
	if acc := r.accounts[id]; acc != nil {
		acc.Credentials = creds
	}
	return nil
}

func (r *guardTestAccountRepo) Update(_ context.Context, acc *Account) error {
	if acc != nil {
		r.accounts[acc.ID] = acc
	}
	return nil
}

func (r *guardTestAccountRepo) UpdateExtra(_ context.Context, id int64, updates map[string]any) error {
	if r.extraUpdates == nil {
		r.extraUpdates = make(map[int64]map[string]any)
	}
	r.extraUpdates[id] = updates
	if acc := r.accounts[id]; acc != nil {
		if acc.Extra == nil {
			acc.Extra = map[string]any{}
		}
		for k, v := range updates {
			acc.Extra[k] = v
		}
	}
	return nil
}

func (r *guardTestAccountRepo) ClearRateLimit(_ context.Context, id int64) error {
	r.clearedRLIDs = append(r.clearedRLIDs, id)
	return nil
}

type guardTestGrokOAuth struct {
	token *GrokTokenInfo
	err   error
	calls int
}

func (g *guardTestGrokOAuth) RefreshAccountToken(_ context.Context, _ *Account) (*GrokTokenInfo, error) {
	g.calls++
	return g.token, g.err
}

func (g *guardTestGrokOAuth) BuildAccountCredentials(info *GrokTokenInfo) map[string]any {
	return map[string]any{
		"access_token":      info.AccessToken,
		"refresh_token":     info.RefreshToken,
		"subscription_tier": info.SubscriptionTier,
	}
}

type guardTestMonitorStore struct {
	resetIn         CodingMeterBaselineResetInput
	resetOut        CodingMeterBaselineResetResult
	resetCalls      int
	previewPlan     quotaudit.Plan
	previewDigest   string
	correctedIDs    map[int64]bool
	applyCalls      int
	applyInserted   int
	lastApplyMode   string
	lastApplyDigest string
}

func (guardTestMonitorStore) ListOfficialParents(context.Context) ([]UsageMonitorParentRow, error) {
	return nil, nil
}
func (guardTestMonitorStore) ListStampedParentIDs(context.Context, time.Time) ([]int64, error) {
	return nil, nil
}
func (guardTestMonitorStore) ListLatestStamps(context.Context, []int64, time.Time) ([]UsageMonitorStamp, error) {
	return nil, nil
}
func (guardTestMonitorStore) ListWindowUsage(context.Context, []UsageMonitorWindowQuery, time.Duration) ([]UsageMonitorWindowUsage, error) {
	return nil, nil
}
func (guardTestMonitorStore) ListLiveUsers(context.Context) ([]UsageMonitorUserRow, error) {
	return nil, nil
}
func (guardTestMonitorStore) ListExperimentGroupIDs(context.Context) ([]int64, error) {
	return nil, nil
}
func (guardTestMonitorStore) ListExperimentRequestCounts(context.Context, []int64, time.Time, time.Time) ([]UsageMonitorExperimentCount, error) {
	return nil, nil
}
func (guardTestMonitorStore) AdjustPurposeWallet(context.Context, PurposeWalletAdjust) (PurposeWalletAdjustResult, error) {
	return PurposeWalletAdjustResult{}, nil
}
func (guardTestMonitorStore) ListPurposeAdjustments(context.Context, PurposeAdjustmentQuery) ([]PurposeAdjustmentAudit, error) {
	return nil, nil
}

func (s *guardTestMonitorStore) ResetCodingMeterBaseline(_ context.Context, in CodingMeterBaselineResetInput) (CodingMeterBaselineResetResult, error) {
	s.resetCalls++
	s.resetIn = in
	return s.resetOut, nil
}

func (s *guardTestMonitorStore) PreviewCodingQuotaAudit(_ context.Context, _ int64, _, _ time.Time, _ string) (quotaudit.Plan, string, error) {
	return s.previewPlan, s.previewDigest, nil
}

func (s *guardTestMonitorStore) ApplyCodingQuotaAuditMode(_ context.Context, _ quotaudit.Plan, digest, _, _, mode string) (int, error) {
	s.applyCalls++
	s.lastApplyDigest = digest
	s.lastApplyMode = mode
	return s.applyInserted, nil
}

func (s *guardTestMonitorStore) ListCorrectedCodingRequestIDs(_ context.Context, _ []int64) (map[int64]bool, error) {
	return s.correctedIDs, nil
}

func TestResyncParentSubscriptionRefreshesTokenClearsAlertsAndResetsMeter(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	account := &Account{
		ID:       14,
		Name:     "Grok Build",
		Platform: PlatformGrok,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":      "old-jwt",
			"refresh_token":     "refresh-xyz",
			"subscription_tier": "free",
			"base_url":          "https://api.x.ai",
		},
		Extra: map[string]any{
			"subscription_tier": "supergrok_heavy",
			SubscriptionGuardExtraKey: SubscriptionGuardState{
				LastPaidTier:    "supergrok_heavy",
				CurrentTier:     "free",
				DowngradedAt:    "2026-11-29T10:41:25Z",
				DowngradeReason: "tier_downgraded: supergrok_heavy -> free",
			},
		},
	}
	repo := &guardTestAccountRepo{accounts: map[int64]*Account{14: account}}
	oauth := &guardTestGrokOAuth{
		token: &GrokTokenInfo{
			AccessToken:      "fresh-jwt",
			RefreshToken:     "refresh-xyz-2",
			SubscriptionTier: "supergrok_plus",
		},
	}
	store := &guardTestMonitorStore{
		resetOut: CodingMeterBaselineResetResult{
			AccountID:          14,
			Purpose:            PurposeGrok,
			MeterExisted:       true,
			PreviousUsed:       "100.00000000",
			NewUsed:            "0.00000000",
			CalibrationStarted: now,
			UnmeteredPending:   3,
		},
	}

	svc := NewUsageMonitorService(store)
	svc.now = func() time.Time { return now }
	svc.SetParentResyncDeps(ParentResyncDeps{
		AccountRepo: repo,
		GrokOAuth:   oauth,
	})

	// Reject unconfirmed or empty note.
	_, err := svc.ResyncParentSubscription(context.Background(), ResyncParentSubscriptionInput{
		ActorUserID: 1, AccountID: 14, Note: "renewed", Confirm: false, ResetMeter: true,
	})
	require.Error(t, err)
	_, err = svc.ResyncParentSubscription(context.Background(), ResyncParentSubscriptionInput{
		ActorUserID: 1, AccountID: 14, Note: "   ", Confirm: true, ResetMeter: true,
	})
	require.Error(t, err)

	// Happy path refreshes JWT, aligns extra, clears rate limit, resets meter baseline.
	res, err := svc.ResyncParentSubscription(context.Background(), ResyncParentSubscriptionInput{
		ActorUserID: 7,
		AccountID:   14,
		Note:        "Renewed to Super $100",
		Confirm:     true,
		ResetMeter:  true,
	})
	require.NoError(t, err)
	require.Equal(t, 1, oauth.calls)
	require.True(t, res.TokenRefreshed)
	require.True(t, res.RateLimitClear)
	require.Equal(t, "free", res.PreviousTier)
	require.Equal(t, "supergrok_plus", res.CurrentTier)
	require.Equal(t, "https://api.x.ai", account.GetCredential("base_url"))
	require.Equal(t, []int64{14}, repo.clearedRLIDs)
	require.Equal(t, 1, store.resetCalls)
	require.Equal(t, "0", store.resetIn.UsedPercent)
	require.NotNil(t, res.MeterReset)
	require.Equal(t, int64(3), res.MeterReset.UnmeteredPending)

	guard := ParseSubscriptionGuardState(account.Extra)
	require.Equal(t, "supergrok_plus", guard.LastPaidTier)
	require.Equal(t, "supergrok_plus", guard.CurrentTier)
	require.Empty(t, guard.DowngradedAt)
	require.Empty(t, guard.DowngradeReason)
	require.Equal(t, int64(7), guard.LastResyncedBy)
	require.Equal(t, "Renewed to Super $100", guard.LastResyncedNote)
	require.Equal(t, "supergrok_plus", account.Extra["subscription_tier"])
}

func TestParentQuotaAuditPreviewAndApplyValidation(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	digest := strings.Repeat("b", 64)
	plan := quotaudit.Plan{
		Algorithm: "same-window-recovery-v1",
		AccountID: 14,
		From:      now.Add(-24 * time.Hour),
		To:        now,
		Episodes: []quotaudit.Episode{
			{
				ID:     "spike:test",
				Reason: "rate_explosion",
				Credit: "96.00000000",
				Entries: []quotaudit.Entry{
					{RequestID: 101, UserID: 9, Purpose: "grok", Before: "48.00000000", Delta: "-48.00000000"},
					{RequestID: 102, UserID: 9, Purpose: "grok", Before: "48.00000000", Delta: "-48.00000000"},
				},
			},
		},
	}
	store := &guardTestMonitorStore{
		previewPlan:   plan,
		previewDigest: digest,
		correctedIDs:  map[int64]bool{101: true},
		applyInserted: 1,
	}
	svc := NewUsageMonitorService(store)
	svc.now = func() time.Time { return now }

	preview, err := svc.PreviewParentQuotaAudit(context.Background(), CodingQuotaAuditPreviewInput{
		AccountID: 14,
		Mode:      quotaudit.ModeAll,
	})
	require.NoError(t, err)
	require.Equal(t, digest, preview.Digest)
	require.Equal(t, 1, preview.EpisodeCount)
	require.Equal(t, 2, preview.EntryCount)
	require.Equal(t, 1, preview.AlreadyCorrectedCount)
	require.Equal(t, 1, preview.PendingEntryCount)
	require.Equal(t, "96.0000", preview.TotalCredit)
	require.Equal(t, "48.0000", preview.PendingCredit)

	// Reject mismatched digest.
	_, err = svc.ApplyParentQuotaAudit(context.Background(), CodingQuotaAuditApplyInput{
		ActorUserID: 7, AccountID: 14, From: plan.From, To: plan.To,
		Mode: quotaudit.ModeAll, Digest: strings.Repeat("c", 64), Note: "apply", Confirm: true,
	})
	require.Error(t, err)
	require.Zero(t, store.applyCalls)

	// Matching digest succeeds.
	applied, err := svc.ApplyParentQuotaAudit(context.Background(), CodingQuotaAuditApplyInput{
		ActorUserID: 7, AccountID: 14, From: plan.From, To: plan.To,
		Mode: quotaudit.ModeAll, Digest: digest, Note: "reconcile spike", Confirm: true,
	})
	require.NoError(t, err)
	require.Equal(t, 1, store.applyCalls)
	require.Equal(t, 1, applied.InsertedCount)
	require.Equal(t, quotaudit.ModeAll, store.lastApplyMode)
}

