package admin

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

type usageMonitorReader interface {
	Read(ctx context.Context) (*service.UsageMonitorView, error)
	Adjust(ctx context.Context, in service.PurposeAdjustInput) (*service.PurposeAdjustResult, error)
	ListAdjustments(ctx context.Context, query service.PurposeAdjustmentQuery) (*service.PurposeAdjustmentList, error)
}

// UsageMonitorHandler serves the admin usage-monitor read model.
type UsageMonitorHandler struct {
	svc usageMonitorReader
}

// The monitor is a read model assembled from several indexed aggregates. A
// short process-local cache prevents concurrent admin tabs and the live timer
// from issuing the same full scan repeatedly. It does not cache or mutate any
// quota ledger, and all write handlers invalidate it explicitly.
var usageMonitorViewCache = newSnapshotCache(10 * time.Second)

const usageMonitorCacheKey = "admin-usage-monitor"

func invalidateUsageMonitorViewCache() {
	usageMonitorViewCache.Delete(usageMonitorCacheKey)
}

func NewUsageMonitorHandler(svc usageMonitorReader) *UsageMonitorHandler {
	// A new handler normally means a new application wiring. Clearing here also
	// prevents a test or a hot-reloaded handler from reusing another service's
	// snapshot.
	invalidateUsageMonitorViewCache()
	return &UsageMonitorHandler{svc: svc}
}

// Get returns the current monitor.
// GET /api/v1/admin/usage-monitor
func (h *UsageMonitorHandler) Get(c *gin.Context) {
	if h == nil || h.svc == nil {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪"))
		return
	}
	c.Header("Cache-Control", "no-store")
	started := time.Now()
	entry, hit, err := usageMonitorViewCache.GetOrLoad(usageMonitorCacheKey, func() (any, error) {
		return h.svc.Read(c.Request.Context())
	})
	view, ok := entry.Payload.(*service.UsageMonitorView)
	if !ok || view == nil {
		if err == nil {
			err = infraerrors.ServiceUnavailable("USAGE_MONITOR_INVALID", "usage monitor returned an invalid snapshot")
		}
	}
	if hit {
		c.Header("X-MILE-Usage-Monitor-Cache", "hit")
	} else {
		c.Header("X-MILE-Usage-Monitor-Cache", "miss")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		parents := 0
		if view != nil {
			parents = len(view.Parents)
		}
		slog.Warn("usage_monitor_slow", "duration_ms", elapsed.Milliseconds(), "parent_count", parents)
	}
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, view)
}

type purposeAdjustBody struct {
	UserID  int64  `json:"user_id"`
	Purpose string `json:"purpose"`
	Action  string `json:"action"`
	Value   string `json:"value"`
	Note    string `json:"note"`
	Confirm bool   `json:"confirm"`
}

// Adjust changes one purpose wallet.
// POST /api/v1/admin/usage-monitor/adjustments
func (h *UsageMonitorHandler) Adjust(c *gin.Context) {
	if h == nil || h.svc == nil {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪"))
		return
	}
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.ErrorFrom(c, infraerrors.Unauthorized("ADJUSTMENT_ACTOR_REQUIRED", "authentication required"))
		return
	}
	var body purposeAdjustBody
	if err := c.ShouldBindJSON(&body); err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_ADJUSTMENT", "invalid adjustment"))
		return
	}
	out, err := h.svc.Adjust(c.Request.Context(), service.PurposeAdjustInput{
		ActorUserID: subject.UserID,
		UserID:      body.UserID,
		Purpose:     body.Purpose,
		Action:      body.Action,
		Value:       body.Value,
		Note:        body.Note,
		Confirm:     body.Confirm,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	invalidateUsageMonitorViewCache()
	response.Success(c, out)
}

// ListAdjustments returns audit rows. It does not create wallets.
// GET /api/v1/admin/usage-monitor/adjustments
func (h *UsageMonitorHandler) ListAdjustments(c *gin.Context) {
	if h == nil || h.svc == nil {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪"))
		return
	}
	query, err := purposeAdjustmentQuery(c)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	out, err := h.svc.ListAdjustments(c.Request.Context(), query)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, out)
}

func purposeAdjustmentQuery(c *gin.Context) (service.PurposeAdjustmentQuery, error) {
	var query service.PurposeAdjustmentQuery
	if raw := strings.TrimSpace(c.Query("user_id")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return service.PurposeAdjustmentQuery{}, infraerrors.BadRequest("INVALID_ADJUSTMENT_QUERY", "invalid user_id")
		}
		query.UserID = &id
	}
	if raw := strings.TrimSpace(c.Query("before_id")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return service.PurposeAdjustmentQuery{}, infraerrors.BadRequest("INVALID_ADJUSTMENT_QUERY", "invalid before_id")
		}
		query.BeforeID = &id
	}
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit <= 0 {
			return service.PurposeAdjustmentQuery{}, infraerrors.BadRequest("INVALID_ADJUSTMENT_QUERY", "invalid limit")
		}
		query.Limit = limit
	}
	return query, nil
}

type codingResetManager interface {
	ListCodingResets(context.Context) ([]service.CodingQuotaReset, error)
	ConfirmCodingReset(context.Context, service.CodingQuotaReset, int64) (service.CodingQuotaReset, error)
}

// ListCodingResets includes evidence candidates as well as confirmed events.
func (h *UsageMonitorHandler) ListCodingResets(c *gin.Context) {
	manager, ok := h.svc.(codingResetManager)
	if !ok {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("QUOTA_LEDGER_UNAVAILABLE", "quota ledger unavailable"))
		return
	}
	items, err := manager.ListCodingResets(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, map[string]any{"items": items})
}

// ConfirmCodingReset replenishes Codex only, with an idempotent event id.
func (h *UsageMonitorHandler) ConfirmCodingReset(c *gin.Context) {
	manager, ok := h.svc.(codingResetManager)
	if !ok {
		response.ErrorFrom(c, infraerrors.ServiceUnavailable("QUOTA_LEDGER_UNAVAILABLE", "quota ledger unavailable"))
		return
	}
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		response.ErrorFrom(c, infraerrors.Unauthorized("RESET_ACTOR_REQUIRED", "authentication required"))
		return
	}
	var body struct {
		ID          string    `json:"id"`
		EffectiveAt time.Time `json:"effective_at"`
		Note        string    `json:"note"`
		Confirm     bool      `json:"confirm"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || !body.Confirm {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_RESET_EVENT", "explicit confirmation and valid event data are required"))
		return
	}
	out, err := manager.ConfirmCodingReset(c.Request.Context(), service.CodingQuotaReset{ID: body.ID, EffectiveAt: body.EffectiveAt, Note: body.Note}, subject.UserID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	invalidateUsageMonitorViewCache()
	response.Success(c, out)
}
