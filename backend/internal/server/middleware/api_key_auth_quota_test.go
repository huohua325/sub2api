//go:build unit

package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type quotaPoolStore struct {
	service.OfficialPointStore
	used string
	err  error
}

func (s quotaPoolStore) ReadCodingQuotaPool(context.Context, int64, string, int64, time.Time) (*service.CodingQuotaReading, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &service.CodingQuotaReading{Purpose: service.PurposeOpenAI, Used: s.used, Pending: "0"}, nil
}

func TestAPIKeyAuthSeparatesExhaustedQuotaFromLedgerFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("SUB2API_CODING_QUOTA_OPENAI_MODE", "shadow")
	group := &service.Group{ID: 9, Name: "Codex", Status: service.StatusActive, Platform: service.PlatformOpenAI, UsageKind: service.UsageKindCoding, Hydrated: true}
	user := &service.User{ID: 7, Role: service.RoleUser, Status: service.StatusActive, Balance: 10, Concurrency: 3}
	apiKey := &service.APIKey{ID: 100, UserID: user.ID, Key: "quota-key", Status: service.StatusActive, User: user, GroupID: &group.ID, Group: group}
	for _, tc := range []struct {
		name   string
		store  quotaPoolStore
		status int
		code   string
	}{
		{"ledger failure", quotaPoolStore{err: errors.New("database unavailable")}, http.StatusServiceUnavailable, "CODING_QUOTA_UNAVAILABLE"},
		{"exhausted", quotaPoolStore{used: "50"}, http.StatusForbidden, "PURPOSE_QUOTA_EXHAUSTED"},
		{"available", quotaPoolStore{used: "1"}, http.StatusOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{RunMode: config.RunModeStandard}
			keys := service.NewAPIKeyService(&stubApiKeyRepo{getByKey: func(context.Context, string) (*service.APIKey, error) {
				clone := *apiKey
				return &clone, nil
			}}, nil, nil, nil, nil, nil, cfg)
			keys.SetOfficialPoints(service.NewOfficialPointService(nil, tc.store, nil))

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/t", nil)
			req.Header.Set("x-api-key", apiKey.Key)
			newAuthTestRouter(keys, nil, cfg).ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), tc.code)

			google := gin.New()
			google.Use(APIKeyAuthGoogle(keys, cfg))
			google.GET("/t", func(c *gin.Context) { c.Status(http.StatusOK) })
			w = httptest.NewRecorder()
			req = httptest.NewRequest(http.MethodGet, "/t", nil)
			req.Header.Set("x-goog-api-key", apiKey.Key)
			google.ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code, w.Body.String())
		})
	}
}
