-- ADR 0076 A3: "everything X did in this company" is the company's activity feed filtered by actor.
-- The feed reads common.audit_log_entry by (tenant_id, occurred_at_utc DESC); with an actor the same
-- statement also narrows on user_id, so a member's trail would scan the company's whole timeline.
-- This index lets it read only that member's rows, newest first, in the keyset order of the feed.
--
-- Additive: an index only, no row touched. Checked with EXPLAIN on the shipped statement
-- (TestAuditReaderPG_ActorFilterUsesTheTenantUserIndex).
--
-- The migration number is deliberately not the next consecutive one: parallel branches of the same
-- phase add their own migrations, and a shared number would collide when they merge.

-- +goose Up
-- +goose StatementBegin
CREATE INDEX idx_audit_tenant_user_time
    ON common.audit_log_entry (tenant_id, user_id, occurred_at_utc DESC)
    WHERE tenant_id IS NOT NULL AND user_id IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS common.idx_audit_tenant_user_time;
-- +goose StatementEnd
