-- Captured and released reservations are retained forever. Admission and lease
-- recovery only need unfinished rows, so keep those lookups independent of history.
CREATE INDEX CONCURRENTLY IF NOT EXISTS coding_quota_reservations_open
    ON coding_quota_reservations(user_id, purpose, started_at)
    WHERE state IN ('reserved','sent','handoff','unresolved');

CREATE INDEX CONCURRENTLY IF NOT EXISTS coding_quota_reservations_lease
    ON coding_quota_reservations(expires_at, id)
    WHERE state IN ('reserved','sent','handoff');

-- Applied billing tasks are also retained. Monitoring only reads the remainder.
CREATE INDEX CONCURRENTLY IF NOT EXISTS coding_quota_billing_tasks_open
    ON coding_quota_billing_tasks(state, created_at)
    WHERE state IN ('pending','failed');
