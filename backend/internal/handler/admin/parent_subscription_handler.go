package admin

import (
	"context"
	"strconv"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type parentSubscriptionManager interface {
	ResyncParentSubscription(ctx context.Context, in service.ResyncParentSubscriptionInput) (*service.ResyncParentSubscriptionResult, error)
	PreviewParentQuotaAudit(ctx context.Context, in service.CodingQuotaAuditPreviewInput) (*service.CodingQuotaAuditPreviewResult, error)
	ApplyParentQuotaAudit(ctx context.Context, in service.CodingQuotaAuditApplyInput) (*service.CodingQuotaAuditApplyResult, error)
}

type parentPointWeightManager interface {
	ListParentPointWeights(ctx context.Context, accountID int64) (*service.ParentPointWeightHistory, error)
	SetParentPointWeight(ctx context.Context, in service.SetParentPointWeightInput) (*service.SetParentPointWeightResult, error)
}

func parseParentAccountID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_ACCOUNT_ID", "invalid parent account id"))
		return 0, false
	}
	return id, true
}

// ResyncParentSubscription refreshes OAuth credentials, clears transient rate
// limits, probes live quota, and optionally rebuilds coding_quota_meters.
// POST /api/v1/admin/usage-monitor/parents/:id/resync-subscription
func (h *UsageMonitorHandler) ResyncParentSubscription(c *gin.Context) {
	if h == nil || h.svc == nil {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪"))
		return
	}
	manager, ok := h.svc.(parentSubscriptionManager)
	if !ok {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("SUBSCRIPTION_RESYNC_UNAVAILABLE", "订阅同步服务尚未就绪"))
		return
	}
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.ErrorFrom(c, infraerrors.Unauthorized("ACTOR_REQUIRED", "authentication required"))
		return
	}
	accountID, ok := parseParentAccountID(c)
	if !ok {
		return
	}
	var body struct {
		Note       string `json:"note"`
		Confirm    bool   `json:"confirm"`
		ResetMeter *bool  `json:"reset_meter"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_RESYNC_REQUEST", "invalid request payload"))
		return
	}
	resetMeter := true
	if body.ResetMeter != nil {
		resetMeter = *body.ResetMeter
	}
	out, err := manager.ResyncParentSubscription(c.Request.Context(), service.ResyncParentSubscriptionInput{
		ActorUserID: subject.UserID,
		AccountID:   accountID,
		Note:        body.Note,
		Confirm:     body.Confirm,
		ResetMeter:  resetMeter,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	invalidateUsageMonitorViewCache()
	c.Header("Cache-Control", "no-store")
	response.Success(c, out)
}

// PreviewParentQuotaAudit returns a read-only digest-pinned reconciliation plan.
// POST /api/v1/admin/usage-monitor/parents/:id/quota-audit/preview
func (h *UsageMonitorHandler) PreviewParentQuotaAudit(c *gin.Context) {
	if h == nil || h.svc == nil {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪"))
		return
	}
	manager, ok := h.svc.(parentSubscriptionManager)
	if !ok {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("QUOTA_AUDIT_UNAVAILABLE", "账本对账模块尚未就绪"))
		return
	}
	accountID, ok := parseParentAccountID(c)
	if !ok {
		return
	}
	var body struct {
		From *time.Time `json:"from"`
		To   *time.Time `json:"to"`
		Days int        `json:"days"`
		Mode string     `json:"mode"`
	}
	if err := c.ShouldBindJSON(&body); err != nil && err.Error() != "EOF" {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_AUDIT_REQUEST", "invalid request payload"))
		return
	}
	from, to := body.From, body.To
	if from == nil && body.Days > 0 {
		if body.Days > 31 {
			response.ErrorFrom(c, infraerrors.BadRequest("INVALID_AUDIT_INTERVAL", "days must be between 1 and 31"))
			return
		}
		end := time.Now().UTC()
		if to != nil && !to.IsZero() {
			end = to.UTC()
		} else {
			to = &end
		}
		start := end.Add(-time.Duration(body.Days) * 24 * time.Hour)
		from = &start
	}
	out, err := manager.PreviewParentQuotaAudit(c.Request.Context(), service.CodingQuotaAuditPreviewInput{
		AccountID: accountID,
		From:      from,
		To:        to,
		Mode:      body.Mode,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	response.Success(c, out)
}

// ApplyParentQuotaAudit applies a digest-pinned append-only reconciliation plan.
// POST /api/v1/admin/usage-monitor/parents/:id/quota-audit/apply
func (h *UsageMonitorHandler) ApplyParentQuotaAudit(c *gin.Context) {
	if h == nil || h.svc == nil {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪"))
		return
	}
	manager, ok := h.svc.(parentSubscriptionManager)
	if !ok {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("QUOTA_AUDIT_UNAVAILABLE", "账本对账模块尚未就绪"))
		return
	}
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.ErrorFrom(c, infraerrors.Unauthorized("ACTOR_REQUIRED", "authentication required"))
		return
	}
	accountID, ok := parseParentAccountID(c)
	if !ok {
		return
	}
	var body struct {
		From    time.Time `json:"from"`
		To      time.Time `json:"to"`
		Mode    string    `json:"mode"`
		Digest  string    `json:"digest"`
		Note    string    `json:"note"`
		Confirm bool      `json:"confirm"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_AUDIT_REQUEST", "invalid request payload"))
		return
	}
	out, err := manager.ApplyParentQuotaAudit(c.Request.Context(), service.CodingQuotaAuditApplyInput{
		ActorUserID: subject.UserID,
		AccountID:   accountID,
		From:        body.From,
		To:          body.To,
		Mode:        body.Mode,
		Digest:      body.Digest,
		Note:        body.Note,
		Confirm:     body.Confirm,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	invalidateUsageMonitorViewCache()
	c.Header("Cache-Control", "no-store")
	response.Success(c, out)
}

// ListParentPointWeights returns the active weight and append-only history for a parent account.
// GET /api/v1/admin/usage-monitor/parents/:id/point-weights
func (h *UsageMonitorHandler) ListParentPointWeights(c *gin.Context) {
	if h == nil || h.svc == nil {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪"))
		return
	}
	manager, ok := h.svc.(parentPointWeightManager)
	if !ok {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("POINT_WEIGHT_UNAVAILABLE", "母账号容量权重模块尚未就绪"))
		return
	}
	accountID, ok := parseParentAccountID(c)
	if !ok {
		return
	}
	out, err := manager.ListParentPointWeights(c.Request.Context(), accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	response.Success(c, out)
}

// SetParentPointWeight records an admin-confirmed baseline point weight for a parent account.
// POST /api/v1/admin/usage-monitor/parents/:id/point-weight
func (h *UsageMonitorHandler) SetParentPointWeight(c *gin.Context) {
	if h == nil || h.svc == nil {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪"))
		return
	}
	manager, ok := h.svc.(parentPointWeightManager)
	if !ok {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("POINT_WEIGHT_UNAVAILABLE", "母账号容量权重模块尚未就绪"))
		return
	}
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.ErrorFrom(c, infraerrors.Unauthorized("ACTOR_REQUIRED", "authentication required"))
		return
	}
	accountID, ok := parseParentAccountID(c)
	if !ok {
		return
	}
	var body struct {
		PointWeight string     `json:"point_weight"`
		EffectiveAt *time.Time `json:"effective_at"`
		Note        string     `json:"note"`
		Confirm     bool       `json:"confirm"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_POINT_WEIGHT_REQUEST", "invalid request payload"))
		return
	}
	out, err := manager.SetParentPointWeight(c.Request.Context(), service.SetParentPointWeightInput{
		ActorUserID: subject.UserID,
		AccountID:   accountID,
		PointWeight: body.PointWeight,
		EffectiveAt: body.EffectiveAt,
		Note:        body.Note,
		Confirm:     body.Confirm,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	invalidateUsageMonitorViewCache()
	c.Header("Cache-Control", "no-store")
	response.Success(c, out)
}
