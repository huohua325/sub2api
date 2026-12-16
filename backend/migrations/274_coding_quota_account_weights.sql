-- Parent account baseline point weights convert each parent's raw 0..100
-- official weekly percent into unified personal points (default 1 when absent).
-- Append-only audit table: recording a new weight from effective_at onward
-- never rewrites historical requests, capacity events, or personal cycles.
CREATE TABLE coding_quota_account_weights (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL,
    purpose TEXT NOT NULL CHECK (purpose IN ('openai','grok')),
    effective_at TIMESTAMPTZ NOT NULL,
    point_weight NUMERIC(16,8) NOT NULL CHECK (point_weight > 0 AND point_weight <= 100),
    actor TEXT NOT NULL CHECK (length(btrim(actor)) BETWEEN 1 AND 128),
    note TEXT NOT NULL CHECK (length(btrim(note)) BETWEEN 1 AND 2000),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX coding_quota_account_weights_lookup
    ON coding_quota_account_weights(account_id,purpose,effective_at DESC,id DESC);
CREATE TRIGGER coding_quota_account_weights_immutable BEFORE UPDATE OR DELETE ON coding_quota_account_weights
    FOR EACH ROW EXECUTE FUNCTION coding_quota_audit_append_only();
