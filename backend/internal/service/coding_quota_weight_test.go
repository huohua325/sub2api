package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type stubWeightMonitorStore struct {
	UsageMonitorStore
	parents []UsageMonitorParentRow
	weights []CodingAccountPointWeight
	nextID  int64
}

func (s *stubWeightMonitorStore) ListOfficialParents(_ context.Context) ([]UsageMonitorParentRow, error) {
	return s.parents, nil
}

func (s *stubWeightMonitorStore) SumOfficialWindowCost(_ context.Context, _ int64, _ []UsageMonitorWindowQuery, _ time.Duration) ([]OfficialWindowCost, error) {
	return nil, nil
}

func (s *stubWeightMonitorStore) ReadCodingQuotas(_ context.Context, _ []int64, _ time.Time) ([]CodingQuotaReading, error) {
	return nil, nil
}

func (s *stubWeightMonitorStore) ObserveCodingQuota(_ context.Context, _ OfficialQuotaObservation) error {
	return nil
}

func (s *stubWeightMonitorStore) ReconcileCodingQuota(_ context.Context, _ time.Time) error {
	return nil
}

func (s *stubWeightMonitorStore) ListCodingResets(_ context.Context) ([]CodingQuotaReset, error) {
	return nil, nil
}

func (s *stubWeightMonitorStore) ConfirmCodingReset(_ context.Context, v CodingQuotaReset, _ int64) (CodingQuotaReset, error) {
	return v, nil
}

func (s *stubWeightMonitorStore) AppendCodingAccountWeight(_ context.Context, in CodingAccountPointWeight) (CodingAccountPointWeight, error) {
	s.nextID++
	in.ID = s.nextID
	in.CreatedAt = in.EffectiveAt
	s.weights = append([]CodingAccountPointWeight{in}, s.weights...)
	return in, nil
}

func (s *stubWeightMonitorStore) ListCodingAccountWeights(_ context.Context, accountID int64, purpose string, limit int) ([]CodingAccountPointWeight, error) {
	out := make([]CodingAccountPointWeight, 0)
	for _, item := range s.weights {
		if item.AccountID == accountID && item.Purpose == purpose {
			out = append(out, item)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (s *stubWeightMonitorStore) ListCurrentCodingAccountWeights(_ context.Context, asOf time.Time) (map[int64]CodingAccountPointWeight, error) {
	out := make(map[int64]CodingAccountPointWeight)
	for _, item := range s.weights {
		if item.EffectiveAt.After(asOf) {
			continue
		}
		if prev, ok := out[item.AccountID]; !ok || item.EffectiveAt.After(prev.EffectiveAt) || (item.EffectiveAt.Equal(prev.EffectiveAt) && item.ID > prev.ID) {
			out[item.AccountID] = item
		}
	}
	return out, nil
}

func TestParseCodingPointWeight(t *testing.T) {
	_, formatted, err := ParseCodingPointWeight("0.20000000")
	require.NoError(t, err)
	require.Equal(t, "0.2", formatted)

	_, formatted, err = ParseCodingPointWeight("1.0000")
	require.NoError(t, err)
	require.Equal(t, "1", formatted)

	for _, bad := range []string{"", "0", "-0.2", "100.0001", "0.123456789", "abc"} {
		_, _, err := ParseCodingPointWeight(bad)
		require.Error(t, err, "expected invalid weight for %q", bad)
	}
}

func TestUsageMonitorServiceSetAndListParentPointWeights(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	store := &stubWeightMonitorStore{
		parents: []UsageMonitorParentRow{
			{ID: 5, Name: "chatgpt pro 100", Platform: PlatformOpenAI},
			{ID: 18, Name: "GPT plus 1 #1", Platform: PlatformOpenAI},
		},
	}
	svc := NewUsageMonitorService(store)
	svc.now = func() time.Time { return now }

	// Rejects missing confirmation, invalid weight, empty note, and future effective_at.
	_, err := svc.SetParentPointWeight(context.Background(), SetParentPointWeightInput{
		ActorUserID: 2, AccountID: 18, PointWeight: "0.2", Note: "plus", Confirm: false,
	})
	require.Error(t, err)

	_, err = svc.SetParentPointWeight(context.Background(), SetParentPointWeightInput{
		ActorUserID: 2, AccountID: 18, PointWeight: "0", Note: "plus", Confirm: true,
	})
	require.Error(t, err)

	_, err = svc.SetParentPointWeight(context.Background(), SetParentPointWeightInput{
		ActorUserID: 2, AccountID: 18, PointWeight: "0.2", Note: "   ", Confirm: true,
	})
	require.Error(t, err)

	future := now.Add(5 * time.Minute)
	_, err = svc.SetParentPointWeight(context.Background(), SetParentPointWeightInput{
		ActorUserID: 2, AccountID: 18, PointWeight: "0.2", EffectiveAt: &future, Note: "plus", Confirm: true,
	})
	require.Error(t, err)

	// Happy path sets 0.2 on account 18.
	res, err := svc.SetParentPointWeight(context.Background(), SetParentPointWeightInput{
		ActorUserID: 2,
		AccountID:   18,
		PointWeight: "0.20",
		Note:        "Plus $20 scaled to 1/5 Pro 100",
		Confirm:     true,
	})
	require.NoError(t, err)
	require.Equal(t, "1", res.PreviousWeight)
	require.Equal(t, "0.2", res.CurrentWeight)
	require.Equal(t, "admin:2", res.Record.Actor)

	// History lists the recorded entry as active.
	history, err := svc.ListParentPointWeights(context.Background(), 18)
	require.NoError(t, err)
	require.True(t, history.Configured)
	require.Equal(t, "0.2", history.CurrentWeight)
	require.Len(t, history.Items, 1)

	// ApplyMonitor surfaces configured weight on #18 and default "1" on #5.
	points := NewOfficialPointService(nil, store, nil)
	view := &UsageMonitorView{
		GeneratedAt: now,
		Parents: []UsageMonitorParent{
			{AccountID: 5, Name: "chatgpt pro 100", Platform: PlatformOpenAI, Purpose: PurposeOpenAI},
			{AccountID: 18, Name: "GPT plus 1 #1", Platform: PlatformOpenAI, Purpose: PurposeOpenAI},
		},
	}
	points.ApplyMonitor(context.Background(), view)
	require.Equal(t, "1", view.Parents[0].PointWeight)
	require.False(t, view.Parents[0].PointWeightConfigured)
	require.Equal(t, "0.2", view.Parents[1].PointWeight)
	require.True(t, view.Parents[1].PointWeightConfigured)
	require.Equal(t, "Plus $20 scaled to 1/5 Pro 100", view.Parents[1].PointWeightNote)
	require.NotNil(t, view.Parents[1].PointWeightEffectiveAt)
}
