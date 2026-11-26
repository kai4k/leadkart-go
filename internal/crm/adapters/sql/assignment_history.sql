-- AssignmentHistory queries — crm.assignment_history is RLS+FORCE per
-- ADR 0006 + migration 20260602000001. Append-only: no UPDATE / DELETE.
-- batch_id (migration 20261126000020) is set by the bulk reassignment call (ADR 0076 L6).

-- name: InsertAssignmentHistory :exec
INSERT INTO crm.assignment_history (
    id, tenant_id, lead_id,
    previous_assignee_membership_id, assignee_membership_id,
    assigned_by_membership_id, reason, assigned_at, created_at, batch_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: GetAssignmentHistoryByID :one
SELECT id, tenant_id, lead_id,
       previous_assignee_membership_id, assignee_membership_id,
       assigned_by_membership_id, reason, assigned_at, created_at, batch_id
FROM   crm.assignment_history
WHERE  id = $1;

-- name: ListAssignmentHistoryPageByLead :many
-- One keyset page of a lead's history, newest first on (assigned_at, id) per ADR 0038 (LIMIT is
-- page_size + 1: peek one extra). The explicit tenant_id is what lets the (tenant_id, lead_id, ...) index
-- serve the read: the RLS policy is an OR with is_platform(), which never becomes an index condition.
SELECT id, tenant_id, lead_id,
       previous_assignee_membership_id, assignee_membership_id,
       assigned_by_membership_id, reason, assigned_at, created_at, batch_id
FROM   crm.assignment_history
WHERE  tenant_id = $1
  AND  lead_id = $2
  AND  (sqlc.narg('cursor_assigned_at')::timestamptz IS NULL OR
        (assigned_at, id) < (sqlc.narg('cursor_assigned_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY assigned_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListAssignmentHistoryByLead :many
SELECT id, tenant_id, lead_id,
       previous_assignee_membership_id, assignee_membership_id,
       assigned_by_membership_id, reason, assigned_at, created_at, batch_id
FROM   crm.assignment_history
WHERE  lead_id = $1
ORDER  BY assigned_at DESC, id DESC;
