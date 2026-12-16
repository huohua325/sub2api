package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubIsolatedGroupHandlerSvc struct {
	*service.UsageMonitorService
	items []service.IsolatedCodingGroup
	last  struct {
		id      int64
		enabled bool
	}
}

func (s *stubIsolatedGroupHandlerSvc) ListIsolatedCodingGroups(context.Context) ([]service.IsolatedCodingGroup, error) {
	return s.items, nil
}

func (s *stubIsolatedGroupHandlerSvc) SetIsolatedCodingGroup(_ context.Context, groupID int64, enabled bool) (*service.IsolatedCodingGroup, error) {
	s.last.id = groupID
	s.last.enabled = enabled
	return &service.IsolatedCodingGroup{
		GroupID:     groupID,
		Name:        "Codex Plus（内测）",
		Platform:    service.PlatformOpenAI,
		Purpose:     service.PurposeOpenAI,
		IsExclusive: true,
		Enabled:     enabled,
		PointBudget: "100",
	}, nil
}

func TestUsageMonitorHandlerIsolatedCodingGroups(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &stubIsolatedGroupHandlerSvc{
		UsageMonitorService: service.NewUsageMonitorService(handlerAdjustStore{t: t}),
		items: []service.IsolatedCodingGroup{
			{GroupID: 19, Name: "Codex Plus（内测）", Platform: "openai", Purpose: "openai", IsExclusive: true, Enabled: true, PointBudget: "100"},
		},
	}
	handler := NewUsageMonitorHandler(stub)
	r := gin.New()
	r.GET("/isolated-groups", handler.ListIsolatedCodingGroups)
	r.PUT("/isolated-groups/:id", handler.SetIsolatedCodingGroup)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/isolated-groups", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var listResp struct {
		Data struct {
			Items []service.IsolatedCodingGroup `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listResp))
	require.Len(t, listResp.Data.Items, 1)
	require.Equal(t, "100", listResp.Data.Items[0].PointBudget)

	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPut, "/isolated-groups/19", bytes.NewBufferString(`{"enabled":true}`))
	req2.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w2, req2)
	require.Equal(t, http.StatusOK, w2.Code)
	require.Equal(t, int64(19), stub.last.id)
	require.True(t, stub.last.enabled)
}
