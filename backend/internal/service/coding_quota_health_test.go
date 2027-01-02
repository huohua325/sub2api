package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type codingHealthStore struct {
	OfficialPointStore
	health CodingQuotaHealth
	err    error
	reads  int
}

func (s *codingHealthStore) ReadCodingQuotaHealth(context.Context, CodingQuotaHealthQuery) (CodingQuotaHealth, error) {
	s.reads++
	return s.health, s.err
}

type codingHealthNotifier chan []string

func (codingHealthNotifier) NotifySubscriptionAnomaly(context.Context, int64, string, string, string, string) {
}
func (n codingHealthNotifier) NotifyCodingQuotaHealth(_ context.Context, problems []string) {
	n <- problems
}

func TestCodingHealthAlertsOncePerCooldown(t *testing.T) {
	now := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)
	store := &codingHealthStore{health: CodingQuotaHealth{OverdueTasks: 2, MaxAttempts: 9, OldestTask: now.Add(-time.Hour), FailedTasks: 1,
		Unresolved: codingHealthUnresolvedMin, StaleMeters: []CodingStaleMeter{{AccountID: 10, Name: "A", Purpose: PurposeOpenAI, ObservedAt: now.Add(-2 * time.Hour)}}}}
	sent := make(codingHealthNotifier, 4)
	svc := NewOfficialPointService(nil, store, nil)
	svc.SetAlertNotifier(sent)
	check := func(at time.Time) []string {
		t.Helper()
		svc.checkCodingHealth(context.Background(), at)
		select {
		case problems := <-sent:
			return problems
		case <-time.After(200 * time.Millisecond):
			return nil
		}
	}
	require.Len(t, check(now), 4)
	require.Nil(t, check(now.Add(10*time.Second)))
	require.Equal(t, 1, store.reads, "the ten-second loop must not query every cycle")
	require.Nil(t, check(now.Add(2*time.Minute)), "an unchanged condition stays quiet during the cooldown")

	store.health.FailedTasks = 3
	store.health.StaleMeters = append(store.health.StaleMeters, CodingStaleMeter{AccountID: 20, Name: "B"})
	require.Len(t, check(now.Add(4*time.Minute)), 2, "only the new failures and the new account are reported")
	require.Len(t, check(now.Add(7*time.Hour)), 4, "ongoing conditions repeat after the cooldown; old failures do not")

	store.err = errors.New("database unavailable")
	require.Nil(t, check(now.Add(20*time.Hour)))
}

func TestCodingHealthIgnoresNormalWork(t *testing.T) {
	svc := NewOfficialPointService(nil, nil, nil)
	require.Empty(t, svc.newCodingHealthProblems(CodingQuotaHealth{Unresolved: codingHealthUnresolvedMin - 1}, time.Now()))
}

func TestCodingHealthEmailEscapesAccountNames(t *testing.T) {
	body := codingHealthEmailBody([]string{`<img src=x>`})
	require.NotContains(t, body, "<img")
	require.Contains(t, body, "&lt;img src=x&gt;")
}

type codingPoolStore struct {
	OfficialPointStore
	reading *CodingQuotaReading
	err     error
	group   int64
}

func (s *codingPoolStore) ReadCodingQuotaPool(_ context.Context, _ int64, _ string, group int64, _ time.Time) (*CodingQuotaReading, error) {
	s.group = group
	return s.reading, s.err
}

func TestCheckPoolSeparatesExhaustionFromLedgerFailure(t *testing.T) {
	reading := func(used string) *CodingQuotaReading {
		return &CodingQuotaReading{Purpose: PurposeOpenAI, Used: used, Pending: "0"}
	}
	for _, tc := range []struct {
		name, mode string
		store      *codingPoolStore
		want       error
	}{
		{"read failure", "shadow", &codingPoolStore{err: errors.New("database unavailable")}, ErrCodingQuotaUnavailable},
		{"missing wallet", "shadow", &codingPoolStore{}, ErrCodingQuotaUnavailable},
		{"exhausted", "shadow", &codingPoolStore{reading: reading("50")}, ErrCodingQuotaExhausted},
		{"available", "shadow", &codingPoolStore{reading: reading("49")}, nil},
		{"enforce defers failures to admission", "enforce", &codingPoolStore{err: errors.New("database unavailable")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SUB2API_CODING_QUOTA_OPENAI_MODE", tc.mode)
			svc := NewOfficialPointService(nil, tc.store, nil)
			checked, err := svc.CheckPool(context.Background(), 1, PurposeOpenAI, 19)
			require.True(t, checked)
			require.Equal(t, tc.want, err)
			require.Equal(t, int64(19), tc.store.group)
			blocked, _ := svc.BlocksForGroup(context.Background(), 1, PurposeOpenAI, 19)
			require.Equal(t, tc.want != nil, blocked)
		})
	}
}
