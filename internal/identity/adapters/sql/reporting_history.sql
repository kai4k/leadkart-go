-- Reporting-line history — identity.reporting_line_history is RLS+FORCE and append-only (ADR 0076 L12).

-- name: InsertReportingLineHistory :exec
-- One row per manager change, written in the transaction of the change itself.
INSERT INTO identity.reporting_line_history (
    id, tenant_id, membership_id, previous_manager_id, manager_id,
    changed_by_membership_id, act_operator_id, reason, batch_id, changed_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: ListReportingLineHistoryForMember :many
-- A member's history, newest first, keyset (changed_at DESC, id DESC) past the boundary;
-- idx_reporting_history_member.
SELECT id, tenant_id, membership_id, previous_manager_id, manager_id,
       changed_by_membership_id, act_operator_id, reason, batch_id, changed_at
FROM   identity.reporting_line_history
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
  AND  membership_id = sqlc.arg(membership_id)::uuid
  AND  (changed_at, id) < (sqlc.arg(before_changed_at)::timestamptz, sqlc.arg(before_id)::uuid)
ORDER  BY changed_at DESC, id DESC
LIMIT  sqlc.arg('limit');
