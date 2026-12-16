package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOfficialPointBudgetSupportsIsolatedGroupsOver100(t *testing.T) {
	normalized, err := NormalizeOfficialPointBudget(OfficialPointBudget{
		OpenAI: "50",
		Grok:   "30",
		Groups: map[string]string{
			"19": "150",
			"25": "250.5",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "50", normalized.ForPool(PurposeOpenAI, 0))
	require.Equal(t, "30", normalized.ForPool(PurposeGrok, 0))
	require.Equal(t, "150", normalized.ForPool(PurposeOpenAI, 19))
	require.Equal(t, "250.5", normalized.ForPool(PurposeOpenAI, 25))
	// Unconfigured isolated group falls back to platform cap.
	require.Equal(t, "50", normalized.ForPool(PurposeOpenAI, 99))

	// Reject non-numeric group keys or out-of-range caps.
	_, err = NormalizeOfficialPointBudget(OfficialPointBudget{
		OpenAI: "50",
		Grok:   "30",
		Groups: map[string]string{"abc": "100"},
	})
	require.Error(t, err)

	_, err = NormalizeOfficialPointBudget(OfficialPointBudget{
		OpenAI: "50",
		Grok:   "30",
		Groups: map[string]string{"19": "10001"},
	})
	require.Error(t, err)
}

type stubIsolatedQuotaStore struct {
	readings []CodingQuotaReading
	groups   []IsolatedCodingGroup
	enabled  map[int64]string
}

func (s *stubIsolatedQuotaStore) ListOfficialParents(context.Context) ([]UsageMonitorParentRow, error) {
	return nil, nil
}
func (s *stubIsolatedQuotaStore) SumOfficialWindowCost(context.Context, int64, []UsageMonitorWindowQuery, time.Duration) ([]OfficialWindowCost, error) {
	return nil, nil
}
func (s *stubIsolatedQuotaStore) ReadCodingQuotas(context.Context, []int64, time.Time) ([]CodingQuotaReading, error) {
	return s.readings, nil
}
func (s *stubIsolatedQuotaStore) ObserveCodingQuota(context.Context, OfficialQuotaObservation) error {
	return nil
}
func (s *stubIsolatedQuotaStore) ReconcileCodingQuota(context.Context, time.Time) error { return nil }
func (s *stubIsolatedQuotaStore) ListCodingResets(context.Context) ([]CodingQuotaReset, error) {
	return nil, nil
}
func (s *stubIsolatedQuotaStore) ConfirmCodingReset(context.Context, CodingQuotaReset, int64) (CodingQuotaReset, error) {
	return CodingQuotaReset{}, nil
}
func (s *stubIsolatedQuotaStore) ListIsolatedCodingGroups(context.Context) ([]IsolatedCodingGroup, error) {
	return s.groups, nil
}
func (s *stubIsolatedQuotaStore) ListEnabledIsolatedCodingGroupPurposes(context.Context) (map[int64]string, error) {
	return s.enabled, nil
}
func (s *stubIsolatedQuotaStore) SetIsolatedCodingGroup(_ context.Context, groupID int64, enabled bool) (*IsolatedCodingGroup, error) {
	if s.enabled == nil {
		s.enabled = map[int64]string{}
	}
	if enabled {
		s.enabled[groupID] = PurposeOpenAI
	} else {
		delete(s.enabled, groupID)
	}
	return &IsolatedCodingGroup{GroupID: groupID, Name: "Codex Plus", Platform: PlatformOpenAI, Purpose: PurposeOpenAI, Enabled: enabled}, nil
}

func TestOfficialPointServiceBlocksAndApplyMonitorIsolateGroupPools(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	store := &stubIsolatedQuotaStore{
		enabled: map[int64]string{19: PurposeOpenAI},
		groups: []IsolatedCodingGroup{
			{GroupID: 19, Name: "Codex Plus（内测）", Platform: PlatformOpenAI, Purpose: PurposeOpenAI, IsExclusive: true, Enabled: true},
		},
		readings: []CodingQuotaReading{
			{UserID: 2, Purpose: PurposeOpenAI, GroupID: 0, Used: "10", Pending: "0", Start: now.Add(-24 * time.Hour), End: now.Add(6 * 24 * time.Hour)},
			{UserID: 2, Purpose: PurposeOpenAI, GroupID: 19, GroupName: "Codex Plus（内测）", Used: "60", Pending: "0", Start: now.Add(-24 * time.Hour), End: now.Add(6 * 24 * time.Hour)},
			{UserID: 2, Purpose: PurposeGrok, GroupID: 0, Used: "0", Pending: "0", Start: now.Add(-24 * time.Hour), End: now.Add(6 * 24 * time.Hour)},
		},
	}
	svc := NewOfficialPointService(nil, store, nil)
	svc.now = func() time.Time { return now }

	// Default OpenAI budget is 50: shared pool (10 < 50) is NOT blocked, isolated group #19 (60 >= 50) IS blocked.
	blockedShared, checkedShared := svc.BlocksForGroup(context.Background(), 2, PurposeOpenAI, 0)
	require.True(t, checkedShared)
	require.False(t, blockedShared)

	blockedPlus, checkedPlus := svc.BlocksForGroup(context.Background(), 2, PurposeOpenAI, 19)
	require.True(t, checkedPlus)
	require.True(t, blockedPlus)

	// IsolatedGroupID recognizes #19 and returns 0 for #9 and unified composite group #17.
	require.Equal(t, int64(19), svc.IsolatedGroupID(context.Background(), &Group{ID: 19, Platform: PlatformOpenAI, UsageKind: UsageKindCoding}))
	require.Equal(t, int64(0), svc.IsolatedGroupID(context.Background(), &Group{ID: 9, Platform: PlatformOpenAI, UsageKind: UsageKindCoding}))
	require.Equal(t, int64(0), svc.IsolatedGroupID(context.Background(), &Group{ID: 17, Platform: PlatformComposite, UsageKind: UsageKindCoding}))

	// ApplyMonitor appends group:19 wallet and isolated_groups metadata.
	view := &UsageMonitorView{
		GeneratedAt: now,
		Users: []UsageMonitorUser{
			{ID: 2, Email: "admin@example.com", Role: "admin", Wallets: []UsageMonitorWallet{{Purpose: PurposeOpenAI}, {Purpose: PurposeGrok}}},
		},
	}
	svc.ApplyMonitor(context.Background(), view)
	require.Len(t, view.IsolatedGroups, 1)
	require.Equal(t, int64(19), view.IsolatedGroups[0].GroupID)
	require.Len(t, view.Users[0].Wallets, 3)
	isoWallet := view.Users[0].Wallets[2]
	require.Equal(t, "group:19", isoWallet.Purpose)
	require.Equal(t, PurposeOpenAI, isoWallet.BasePurpose)
	require.NotNil(t, isoWallet.GroupID)
	require.Equal(t, int64(19), *isoWallet.GroupID)
	require.Equal(t, "Codex Plus（内测）", isoWallet.GroupName)
	require.True(t, isoWallet.Blocked)
}
