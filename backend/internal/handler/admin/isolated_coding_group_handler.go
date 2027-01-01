package admin

import (
	"context"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type isolatedCodingGroupService interface {
	ListIsolatedCodingGroups(ctx context.Context) ([]service.IsolatedCodingGroup, error)
	SetIsolatedCodingGroup(ctx context.Context, groupID int64, enabled bool) (*service.IsolatedCodingGroup, error)
}

type setIsolatedCodingGroupRequest struct {
	Enabled bool `json:"enabled"`
}

func (h *UsageMonitorHandler) ListIsolatedCodingGroups(c *gin.Context) {
	svc, ok := h.svc.(isolatedCodingGroupService)
	if !ok {
		response.Error(c, 503, "isolated coding group service unavailable")
		return
	}
	items, err := svc.ListIsolatedCodingGroups(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	response.Success(c, gin.H{"items": items})
}

func (h *UsageMonitorHandler) SetIsolatedCodingGroup(c *gin.Context) {
	svc, ok := h.svc.(isolatedCodingGroupService)
	if !ok {
		response.Error(c, 503, "isolated coding group service unavailable")
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || groupID <= 0 {
		response.BadRequest(c, "invalid group ID")
		return
	}
	var req setIsolatedCodingGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid isolated coding group payload")
		return
	}
	item, err := svc.SetIsolatedCodingGroup(c.Request.Context(), groupID, req.Enabled)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	invalidateUsageMonitorViewCache()
	c.Header("Cache-Control", "no-store")
	response.Success(c, item)
}
