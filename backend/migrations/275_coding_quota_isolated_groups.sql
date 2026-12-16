-- Opt-in isolated per-group coding quota pools (e.g. ChatGPT Plus preview group).
-- Preserves existing shared openai/grok pools and leaves groups/personal_quota_resets columns untouched.

CREATE TABLE IF NOT EXISTS coding_quota_isolated_groups (
    group_id BIGINT PRIMARY KEY REFERENCES groups(id),
    purpose TEXT NOT NULL CHECK (purpose IN ('openai', 'grok')),
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX IF NOT EXISTS coding_quota_isolated_groups_enabled
    ON coding_quota_isolated_groups(enabled, purpose, group_id);

ALTER TABLE coding_quota_requests
    ADD COLUMN IF NOT EXISTS quota_group_id BIGINT REFERENCES groups(id);

CREATE INDEX IF NOT EXISTS coding_quota_requests_user_group_period
    ON coding_quota_requests(user_id, purpose, quota_group_id, started_at)
    WHERE quota_group_id IS NOT NULL;

ALTER TABLE coding_quota_reservations
    ADD COLUMN IF NOT EXISTS quota_group_id BIGINT REFERENCES groups(id);

CREATE INDEX IF NOT EXISTS coding_quota_reservations_user_group_state
    ON coding_quota_reservations(user_id, purpose, quota_group_id, state, started_at)
    WHERE quota_group_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS personal_quota_reset_scopes (
    reset_id TEXT PRIMARY KEY REFERENCES personal_quota_resets(id),
    group_id BIGINT NOT NULL REFERENCES groups(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX IF NOT EXISTS personal_quota_reset_scopes_group
    ON personal_quota_reset_scopes(group_id, reset_id);

DROP TRIGGER IF EXISTS personal_quota_reset_scopes_immutable ON personal_quota_reset_scopes;
CREATE TRIGGER personal_quota_reset_scopes_immutable
    BEFORE UPDATE OR DELETE ON personal_quota_reset_scopes
    FOR EACH ROW EXECUTE FUNCTION coding_quota_audit_append_only();
