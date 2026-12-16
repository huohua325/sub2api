package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.IsolatedCodingGroupStore = (*UsageMonitorRepository)(nil)

// ListIsolatedCodingGroups lists all active OpenAI/Grok coding groups with their
// opt-in isolated coding quota status.
func (r *UsageMonitorRepository) ListIsolatedCodingGroups(ctx context.Context) ([]service.IsolatedCodingGroup, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT g.id,
       COALESCE(to_jsonb(g)->>'name', 'Group ' || g.id::text) AS name,
       lower(btrim(COALESCE(to_jsonb(g)->>'platform', ''))) AS platform,
       COALESCE((to_jsonb(g)->>'is_exclusive')::boolean, FALSE) AS is_exclusive,
       COALESCE(ig.enabled, FALSE) AS enabled
FROM groups g
LEFT JOIN coding_quota_isolated_groups ig ON ig.group_id = g.id
WHERE g.deleted_at IS NULL
  AND COALESCE(to_jsonb(g)->>'status', 'active') = 'active'
  AND lower(btrim(COALESCE(g.usage_kind, ''))) = 'coding'
  AND lower(btrim(COALESCE(to_jsonb(g)->>'platform', ''))) IN ('openai', 'grok')
ORDER BY COALESCE(ig.enabled, FALSE) DESC, g.id ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]service.IsolatedCodingGroup, 0)
	for rows.Next() {
		var item service.IsolatedCodingGroup
		if err := rows.Scan(&item.GroupID, &item.Name, &item.Platform, &item.IsExclusive, &item.Enabled); err != nil {
			return nil, err
		}
		item.Purpose = item.Platform
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListEnabledIsolatedCodingGroupPurposes returns enabled group_id -> purpose
// mappings for gateway quota routing and blocking.
func (r *UsageMonitorRepository) ListEnabledIsolatedCodingGroupPurposes(ctx context.Context) (map[int64]string, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT ig.group_id, ig.purpose
FROM coding_quota_isolated_groups ig
JOIN groups g ON g.id = ig.group_id
WHERE ig.enabled
  AND g.deleted_at IS NULL
  AND COALESCE(to_jsonb(g)->>'status', 'active') = 'active'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[int64]string)
	for rows.Next() {
		var groupID int64
		var purpose string
		if err := rows.Scan(&groupID, &purpose); err != nil {
			return nil, err
		}
		out[groupID] = purpose
	}
	return out, rows.Err()
}

// SetIsolatedCodingGroup enables or disables an independent personal quota pool
// for one OpenAI or Grok coding group. Existing shared pools are not modified.
func (r *UsageMonitorRepository) SetIsolatedCodingGroup(ctx context.Context, groupID int64, enabled bool) (*service.IsolatedCodingGroup, error) {
	if groupID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_GROUP_ID", "valid group ID required")
	}
	var name, platform, usageKind, status string
	var isExclusive bool
	err := r.db.QueryRowContext(ctx, `
SELECT COALESCE(to_jsonb(g)->>'name', 'Group ' || g.id::text),
       lower(btrim(COALESCE(to_jsonb(g)->>'platform', ''))),
       lower(btrim(COALESCE(g.usage_kind, ''))),
       COALESCE(to_jsonb(g)->>'status', 'active'),
       COALESCE((to_jsonb(g)->>'is_exclusive')::boolean, FALSE)
FROM groups g
WHERE g.id = $1 AND g.deleted_at IS NULL`, groupID).Scan(&name, &platform, &usageKind, &status, &isExclusive)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, infraerrors.NotFound("GROUP_NOT_FOUND", "group not found")
	}
	if err != nil {
		return nil, err
	}
	if usageKind != service.UsageKindCoding || (platform != service.PlatformOpenAI && platform != service.PlatformGrok) {
		return nil, infraerrors.BadRequest("INVALID_ISOLATED_CODING_GROUP", "isolated coding quota is only supported for OpenAI or Grok coding groups")
	}
	if enabled && !strings.EqualFold(status, "active") {
		return nil, infraerrors.BadRequest("INVALID_ISOLATED_CODING_GROUP", "group must be active to enable isolated coding quota")
	}
	_, err = r.db.ExecContext(ctx, `
INSERT INTO coding_quota_isolated_groups(group_id, purpose, enabled, created_at, updated_at)
VALUES($1, $2, $3, clock_timestamp(), clock_timestamp())
ON CONFLICT(group_id) DO UPDATE
SET purpose = EXCLUDED.purpose,
    enabled = EXCLUDED.enabled,
    updated_at = clock_timestamp()`, groupID, platform, enabled)
	if err != nil {
		return nil, err
	}
	return &service.IsolatedCodingGroup{
		GroupID:     groupID,
		Name:        name,
		Platform:    platform,
		Purpose:     platform,
		IsExclusive: isExclusive,
		Enabled:     enabled,
	}, nil
}
