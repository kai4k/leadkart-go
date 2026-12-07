-- Reporting-line history — identity.reporting_line_history is RLS+FORCE and append-only (ADR 0076 L12).

-- name: InsertReportingLineHistory :exec
-- One row per manager change, written in the transaction of the change itself; every row of
-- one call in ONE multi-row statement (a bulk transfer, a bulk import's chunk). INSERT ...
-- SELECT FROM unnest, never COPY (COPY FROM is refused on a row-level-security table). NULL
-- elements of the id arrays are NULL columns. One tenant per call.
INSERT INTO identity.reporting_line_history (
    id, tenant_id, membership_id, previous_manager_id, manager_id,
    changed_by_membership_id, act_operator_id, reason, batch_id, changed_at
)
SELECT u.id, sqlc.arg(tenant_id)::uuid, u.membership_id, u.previous_manager_id, u.manager_id,
       u.changed_by, u.act_operator_id, u.reason, u.batch_id, u.changed_at
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(membership_ids)::uuid[]) AS membership_id,
               unnest(sqlc.arg(previous_manager_ids)::uuid[]) AS previous_manager_id,
               unnest(sqlc.arg(manager_ids)::uuid[]) AS manager_id,
               unnest(sqlc.arg(changed_bys)::uuid[]) AS changed_by,
               unnest(sqlc.arg(act_operator_ids)::uuid[]) AS act_operator_id,
               unnest(sqlc.arg(reasons)::text[]) AS reason,
               unnest(sqlc.arg(batch_ids)::uuid[]) AS batch_id,
               unnest(sqlc.arg(changed_ats)::timestamptz[]) AS changed_at) AS u;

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
