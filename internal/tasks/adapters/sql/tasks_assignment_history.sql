-- Reassignment trail of tasks (ADR 0076 A1, G4 fix wave I-3) and the per-lead watermark of the
-- lead-assigned events (W7, I-7). Both tables are RLS+FORCE; the history is append-only.

-- name: InsertWorkItemAssignment :exec
INSERT INTO tasks.work_item_assignment_history (
    id, tenant_id, work_item_id,
    previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id,
    reason, batch_id, assigned_at, act_operator_id
) VALUES (
    $1, $2, $3,
    sqlc.narg('previous_assignee')::uuid, $4, sqlc.narg('assigned_by')::uuid,
    $5, sqlc.narg('batch_id')::uuid, $6, sqlc.narg('act_operator_id')::uuid
);

-- name: ListWorkItemAssignments :many
-- A task's reassignment history, newest first, keyset on (assigned_at, id) per ADR 0038. LIMIT is
-- page_size + 1 (peek one extra).
SELECT id, tenant_id, work_item_id,
       previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id,
       reason, batch_id, assigned_at, act_operator_id
FROM   tasks.work_item_assignment_history
WHERE  tenant_id = $1
  AND  work_item_id = $2
  AND  (sqlc.narg('cursor_assigned_at')::timestamptz IS NULL OR
        (assigned_at, id) < (sqlc.narg('cursor_assigned_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY assigned_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: AdvanceLeadOwner :one
-- Records the newest lead assignment seen, by the lead's assignment version (CRM's fencing token); an
-- older (or equal) one leaves the row as it is. Returns the holder of record after the call: the
-- written row when this assignment won, else the row already there.
WITH advanced AS (
    INSERT INTO tasks.lead_owner (tenant_id, lead_id, assignee_membership_id, assignment_version, assigned_at)
    VALUES ($1, $2, $3, $4, now())
    ON CONFLICT (tenant_id, lead_id) DO UPDATE
       SET assignee_membership_id = EXCLUDED.assignee_membership_id,
           assignment_version     = EXCLUDED.assignment_version,
           assigned_at            = now(),
           updated_at             = now()
     WHERE tasks.lead_owner.assignment_version < EXCLUDED.assignment_version
    RETURNING assignee_membership_id
)
SELECT assignee_membership_id FROM advanced
UNION ALL
SELECT o.assignee_membership_id
FROM   tasks.lead_owner o
WHERE  o.tenant_id = $1 AND o.lead_id = $2
  AND  NOT EXISTS (SELECT 1 FROM advanced);
