-- Reassignment trail of tasks (ADR 0076 A1, G4 fix wave I-3) and the per-lead watermark of the
-- lead-assigned events (W7, I-7). Both tables are RLS+FORCE; the history is append-only.

-- name: InsertWorkItemAssignment :exec
INSERT INTO tasks.work_item_assignment_history (
    id, tenant_id, work_item_id,
    previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id,
    reason, batch_id, assigned_at
) VALUES (
    $1, $2, $3,
    sqlc.narg('previous_assignee')::uuid, $4, $5,
    $6, sqlc.narg('batch_id')::uuid, $7
);

-- name: ListWorkItemAssignments :many
-- A task's reassignment history, newest first, keyset on (assigned_at, id) per ADR 0038. LIMIT is
-- page_size + 1 (peek one extra).
SELECT id, tenant_id, work_item_id,
       previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id,
       reason, batch_id, assigned_at
FROM   tasks.work_item_assignment_history
WHERE  tenant_id = $1
  AND  work_item_id = $2
  AND  (sqlc.narg('cursor_assigned_at')::timestamptz IS NULL OR
        (assigned_at, id) < (sqlc.narg('cursor_assigned_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY assigned_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: AdvanceLeadOwner :one
-- Records the newest lead assignment seen; an older (or equal-time) one leaves the row as it is.
-- Returns the holder of record after the call: the written row when this assignment won, else the
-- row already there.
WITH advanced AS (
    INSERT INTO tasks.lead_owner (tenant_id, lead_id, assignee_membership_id, assigned_at)
    VALUES ($1, $2, $3, $4)
    ON CONFLICT (tenant_id, lead_id) DO UPDATE
       SET assignee_membership_id = EXCLUDED.assignee_membership_id,
           assigned_at            = EXCLUDED.assigned_at,
           updated_at             = now()
     WHERE tasks.lead_owner.assigned_at < EXCLUDED.assigned_at
    RETURNING assignee_membership_id
)
SELECT assignee_membership_id FROM advanced
UNION ALL
SELECT o.assignee_membership_id
FROM   tasks.lead_owner o
WHERE  o.tenant_id = $1 AND o.lead_id = $2
  AND  NOT EXISTS (SELECT 1 FROM advanced);
