package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/quotaudit"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubParentSubscriptionService struct {
	*service.UsageMonitorService
	resyncIn  service.ResyncParentSubscriptionInput
	resyncOut *service.ResyncParentSubscriptionResult
	resyncErr error

	previewIn  service.CodingQuotaAuditPreviewInput
	previewOut *service.CodingQuotaAuditPreviewResult
	previewErr error

	applyIn  service.CodingQuotaAuditApplyInput
	applyOut *service.CodingQuotaAuditApplyResult
	applyErr error
}

func (s *stubParentSubscriptionService) ResyncParentSubscription(_ context.Context, in service.ResyncParentSubscriptionInput) (*service.ResyncParentSubscriptionResult, error) {
	s.resyncIn = in
	return s.resyncOut, s.resyncErr
}

func (s *stubParentSubscriptionService) PreviewParentQuotaAudit(_ context.Context, in service.CodingQuotaAuditPreviewInput) (*service.CodingQuotaAuditPreviewResult, error) {
	s.previewIn = in
	return s.previewOut, s.previewErr
}

func (s *stubParentSubscriptionService) ApplyParentQuotaAudit(_ context.Context, in service.CodingQuotaAuditApplyInput) (*service.CodingQuotaAuditApplyResult, error) {
	s.applyIn = in
	return s.applyOut, s.applyErr
}

func TestParentSubscriptionResyncHandlerDefaultsAndValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &stubParentSubscriptionService{
		UsageMonitorService: service.NewUsageMonitorService(handlerAdjustStore{t: t}),
		resyncOut: &service.ResyncParentSubscriptionResult{
			AccountID:      14,
			AccountName:    "Grok Build",
			Platform:       service.PlatformGrok,
			Purpose:        service.PurposeGrok,
			PreviousTier:   "free",
			CurrentTier:    "supergrok_plus",
			TokenRefreshed: true,
			RateLimitClear: true,
		},
	}
	handler := NewUsageMonitorHandler(stub)

	// Invalid account ID -> 400.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: "abc"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/usage-monitor/parents/abc/resync-subscription", strings.NewReader(`{"note":"renewed","confirm":true}`))
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
	handler.ResyncParentSubscription(c)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// Happy path defaults reset_meter to true when omitted.
	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: "14"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/usage-monitor/parents/14/resync-subscription", strings.NewReader(`{"note":"renewed to super $100","confirm":true}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 7})
	handler.ResyncParentSubscription(c)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(7), stub.resyncIn.ActorUserID)
	require.Equal(t, int64(14), stub.resyncIn.AccountID)
	require.True(t, stub.resyncIn.Confirm)
	require.True(t, stub.resyncIn.ResetMeter)
	require.Equal(t, "renewed to super $100", stub.resyncIn.Note)

	// Unconfirmed service rejection surfaces structured error.
	stub.resyncErr = infraerrors.BadRequest("CONFIRMATION_REQUIRED", "confirm required")
	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: "14"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/usage-monitor/parents/14/resync-subscription", strings.NewReader(`{"note":"x","confirm":false,"reset_meter":false}`))
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 7})
	handler.ResyncParentSubscription(c)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.False(t, stub.resyncIn.ResetMeter)
}

func TestParentQuotaAuditPreviewAndApplyHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	digest := strings.Repeat("a", 64)
	stub := &stubParentSubscriptionService{
		UsageMonitorService: service.NewUsageMonitorService(handlerAdjustStore{t: t}),
		previewOut: &service.CodingQuotaAuditPreviewResult{
			Mode:              quotaudit.ModeAll,
			Digest:            digest,
			EpisodeCount:      1,
			EntryCount:        24,
			PendingEntryCount: 24,
			TotalCredit:       "96.0000",
			PendingCredit:     "96.0000",
		},
		applyOut: &service.CodingQuotaAuditApplyResult{
			Mode:          quotaudit.ModeAll,
			Digest:        digest,
			InsertedCount: 24,
			EpisodeCount:  1,
		},
	}
	handler := NewUsageMonitorHandler(stub)

	// Preview rejects days > 31.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: "14"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/usage-monitor/parents/14/quota-audit/preview", strings.NewReader(`{"days":60,"mode":"all"}`))
	handler.PreviewParentQuotaAudit(c)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// Preview with days=7 succeeds and resolves [from, to].
	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: "14"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/usage-monitor/parents/14/quota-audit/preview", strings.NewReader(`{"days":7,"mode":"all"}`))
	handler.PreviewParentQuotaAudit(c)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(14), stub.previewIn.AccountID)
	require.NotNil(t, stub.previewIn.From)
	require.NotNil(t, stub.previewIn.To)
	require.InDelta(t, (7 * 24 * time.Hour).Seconds(), stub.previewIn.To.Sub(*stub.previewIn.From).Seconds(), 2)

	// Apply passes pinned digest, actor, and confirm=true.
	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: "14"}}
	body := `{"from":"2026-11-23T00:00:00Z","to":"2026-11-30T00:00:00Z","mode":"all","digest":"` + digest + `","note":"reconcile spike","confirm":true}`
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/usage-monitor/parents/14/quota-audit/apply", strings.NewReader(body))
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 3})
	handler.ApplyParentQuotaAudit(c)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(3), stub.applyIn.ActorUserID)
	require.Equal(t, digest, stub.applyIn.Digest)
	require.True(t, stub.applyIn.Confirm)
}

