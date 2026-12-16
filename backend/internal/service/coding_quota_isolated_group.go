package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const isolatedCodingGroupCacheTTL = 5 * time.Second

// IsolatedCodingGroup describes one OpenAI/Grok coding group that can opt into
// an independent personal quota pool (separate weekly cap, ledger sum, gateway
// admission/blocking, and personal reset from the shared platform pool).
type IsolatedCodingGroup struct {
	GroupID     int64  `json:"group_id"`
	Name        string `json:"name"`
	Platform    string `json:"platform"`
	Purpose     string `json:"purpose"`
	IsExclusive bool   `json:"is_exclusive"`
	Enabled     bool   `json:"enabled"`
	PointBudget string `json:"point_budget,omitempty"`
}

// CodingQuotaPoolKey returns the canonical map/UI key for a coding quota pool.
// Shared platform pools keep "openai" / "grok"; isolated groups use "group:<id>".
func CodingQuotaPoolKey(purpose string, groupID int64) string {
	if groupID > 0 {
		return fmt.Sprintf("group:%d", groupID)
	}
	return purpose
}

// ParseCodingQuotaPoolKey parses a "group:<id>" pool key.
func ParseCodingQuotaPoolKey(key string) (int64, bool) {
	if !strings.HasPrefix(key, "group:") {
		return 0, false
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(key, "group:"), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// IsolatedCodingGroupStore persists opt-in per-group coding quota isolation.
type IsolatedCodingGroupStore interface {
	ListIsolatedCodingGroups(ctx context.Context) ([]IsolatedCodingGroup, error)
	ListEnabledIsolatedCodingGroupPurposes(ctx context.Context) (map[int64]string, error)
	SetIsolatedCodingGroup(ctx context.Context, groupID int64, enabled bool) (*IsolatedCodingGroup, error)
}

func (s *OfficialPointService) InvalidateIsolatedGroupsCache() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.isolatedGroups = nil
	s.isolatedGroupsAt = time.Time{}
	s.mu.Unlock()
}

func (s *OfficialPointService) enabledIsolatedGroupPurposes(ctx context.Context) map[int64]string {
	if s == nil || s.store == nil {
		return nil
	}
	store, ok := s.store.(IsolatedCodingGroupStore)
	if !ok {
		return nil
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	s.mu.Lock()
	if s.isolatedGroups != nil && now.Sub(s.isolatedGroupsAt) < isolatedCodingGroupCacheTTL {
		cached := s.isolatedGroups
		s.mu.Unlock()
		return cached
	}
	s.mu.Unlock()

	loaded, err := store.ListEnabledIsolatedCodingGroupPurposes(ctx)
	if err != nil {
		// On transient read failure, reuse stale cache if available rather than misrouting.
		s.mu.Lock()
		cached := s.isolatedGroups
		s.mu.Unlock()
		return cached
	}
	if loaded == nil {
		loaded = map[int64]string{}
	}
	s.mu.Lock()
	s.isolatedGroups = loaded
	s.isolatedGroupsAt = now
	s.mu.Unlock()
	return loaded
}

// IsolatedGroupID returns group.ID when group is an active isolated coding pool
// matching its platform purpose; otherwise returns 0 (shared platform pool).
func (s *OfficialPointService) IsolatedGroupID(ctx context.Context, group *Group) int64 {
	if s == nil || group == nil || group.ID <= 0 || IsUnifiedCodingGroup(group) {
		return 0
	}
	purpose := PurposeOfGroup(group.Platform, group.UsageKind)
	if purpose != PurposeOpenAI && purpose != PurposeGrok {
		return 0
	}
	enabled := s.enabledIsolatedGroupPurposes(ctx)
	if enabled == nil {
		return 0
	}
	if p, ok := enabled[group.ID]; ok && p == purpose {
		return group.ID
	}
	return 0
}

// ListIsolatedCodingGroups returns all active OpenAI/Grok coding groups with
// their isolation toggle and effective per-person weekly cap.
func (s *UsageMonitorService) ListIsolatedCodingGroups(ctx context.Context) ([]IsolatedCodingGroup, error) {
	if s == nil || s.store == nil {
		return nil, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "usage monitor unavailable")
	}
	store, ok := s.store.(IsolatedCodingGroupStore)
	if !ok {
		return []IsolatedCodingGroup{}, nil
	}
	groups, err := store.ListIsolatedCodingGroups(ctx)
	if err != nil {
		return nil, err
	}
	budget := DefaultOfficialPointBudget()
	if s.points != nil {
		budget = s.points.Budget(ctx)
	}
	for i := range groups {
		if groups[i].Enabled {
			groups[i].PointBudget = budget.ForPool(groups[i].Purpose, groups[i].GroupID)
		} else {
			groups[i].PointBudget = budget.ForPurpose(groups[i].Purpose)
		}
	}
	return groups, nil
}

// SetIsolatedCodingGroup enables or disables an independent personal quota pool
// for one OpenAI/Grok coding group and invalidates the gateway cache.
func (s *UsageMonitorService) SetIsolatedCodingGroup(ctx context.Context, groupID int64, enabled bool) (*IsolatedCodingGroup, error) {
	if s == nil || s.store == nil {
		return nil, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "usage monitor unavailable")
	}
	if groupID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_GROUP_ID", "valid group ID required")
	}
	store, ok := s.store.(IsolatedCodingGroupStore)
	if !ok {
		return nil, infraerrors.ServiceUnavailable("ISOLATED_QUOTA_UNAVAILABLE", "isolated coding quota store unavailable")
	}
	updated, err := store.SetIsolatedCodingGroup(ctx, groupID, enabled)
	if err != nil {
		return nil, err
	}
	if s.points != nil {
		s.points.InvalidateIsolatedGroupsCache()
		budget := s.points.Budget(ctx)
		if updated.Enabled {
			updated.PointBudget = budget.ForPool(updated.Purpose, updated.GroupID)
		} else {
			updated.PointBudget = budget.ForPurpose(updated.Purpose)
		}
	}
	return updated, nil
}
