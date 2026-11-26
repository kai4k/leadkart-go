-- Audit-log read queries — common.audit_log_entry.
--
-- The table is auto-written per command by the Watermill
-- AuditLoggingMiddleware (per ADR 0027 outbox-doubles-as-audit + the
-- additive common audit table from migration
-- 20260507000001). Reads here are operator-facing — keyset paginated
-- per ADR 0038 + filtered by tenant_id / user_id / action.
--
-- Cross-tenant queries run under TxScopePlatform (the table has no
-- RLS); per-tenant queries also run under platform scope so the
-- handler explicitly authorises before dispatching.

-- name: ListAuditEventsByTenantPage :many
-- Keyset-paginated tenant-scoped events. Backed by
-- idx_audit_log_entry_tenant_occurred (tenant_id, occurred_at_utc DESC)
-- WHERE tenant_id IS NOT NULL.
--
-- Cursor predicate: (occurred_at_utc, id) < ($2, $3) for tuple tie-
-- break. First page sentinel: future timestamp + max UUID.
SELECT id, action, user_id, tenant_id, correlation_id,
       occurred_at_utc, duration_ms, succeeded, failure_reason, payload,
       act_operator_id, act_session_id, act_reason
FROM   common.audit_log_entry
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
-- A re-announcement of an unchanged stored state (the daily anti-entropy job) is
-- not an event in the tenant timeline.
AND    action NOT LIKE '%.policy\_republished.v1'
-- What LeadKart staff read in the company is not the company's timeline: those rows are read
-- through the platform-access route (ADR 0076 P5, ListPlatformAccessPage).
AND    action NOT IN ('platform.scope.read', 'platform.scope.write')
-- ADR 0076 A3: what one member did, active or not. The member is resolved to the acting person
-- inside THIS tenant (a membership of another company resolves to nothing, so it matches nothing).
-- Backed by idx_audit_tenant_user_time (tenant_id, user_id, occurred_at_utc DESC).
AND    (sqlc.narg('actor_membership_id')::uuid IS NULL OR user_id = (
           SELECT m.person_id FROM identity.tenant_memberships m
           WHERE  m.id = sqlc.narg('actor_membership_id')::uuid AND m.tenant_id = sqlc.arg(tenant_id)::uuid))
AND    (sqlc.narg('from_at')::timestamptz IS NULL OR occurred_at_utc >= sqlc.narg('from_at')::timestamptz)
AND    (sqlc.narg('to_at')::timestamptz IS NULL OR occurred_at_utc < sqlc.narg('to_at')::timestamptz)
AND    (occurred_at_utc, id) < (sqlc.arg(before_occurred)::timestamptz, sqlc.arg(before_id)::uuid)
ORDER  BY occurred_at_utc DESC, id DESC
LIMIT  sqlc.arg('limit');

-- name: ListPlatformAccessPage :many
-- The platform-access trail (ADR 0076 P4/P5): one row per request an operator ran in a
-- foreign company. Keyset-paginated like the other audit reads; every filter is optional.
-- Backed by idx_audit_action_time (action, occurred_at_utc DESC).
SELECT id, action, user_id, tenant_id, correlation_id,
       occurred_at_utc, duration_ms, succeeded, failure_reason, payload,
       act_operator_id, act_session_id, act_reason
FROM   common.audit_log_entry
WHERE  action IN ('platform.scope.read', 'platform.scope.write')
AND    (sqlc.narg('operator_id')::uuid IS NULL OR user_id = sqlc.narg('operator_id')::uuid)
AND    (sqlc.narg('tenant_id')::uuid IS NULL OR tenant_id = sqlc.narg('tenant_id')::uuid)
AND    (sqlc.narg('from_at')::timestamptz IS NULL OR occurred_at_utc >= sqlc.narg('from_at')::timestamptz)
AND    (sqlc.narg('to_at')::timestamptz IS NULL OR occurred_at_utc < sqlc.narg('to_at')::timestamptz)
AND    (occurred_at_utc, id) < (sqlc.arg(before_occurred)::timestamptz, sqlc.arg(before_id)::uuid)
ORDER  BY occurred_at_utc DESC, id DESC
LIMIT  sqlc.arg('limit');

-- name: ListAuditEventsByUserPage :many
-- Keyset-paginated user-scoped events. Backed by
-- idx_audit_log_entry_user_occurred (user_id, occurred_at_utc DESC)
-- WHERE user_id IS NOT NULL.
SELECT id, action, user_id, tenant_id, correlation_id,
       occurred_at_utc, duration_ms, succeeded, failure_reason, payload,
       act_operator_id, act_session_id, act_reason
FROM   common.audit_log_entry
WHERE  user_id = $1
AND    (occurred_at_utc, id) < (sqlc.arg(before_occurred)::timestamptz, sqlc.arg(before_id)::uuid)
ORDER  BY occurred_at_utc DESC, id DESC
LIMIT  sqlc.arg('limit');
