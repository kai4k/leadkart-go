-- Trail of reminders following their lead to a new assignee (ADR 0076 W7, G4 fix wave I-3).
-- crm.reminder_assignment_history is RLS+FORCE and append-only.

-- name: InsertReminderAssignment :exec
INSERT INTO crm.reminder_assignment_history (
    id, tenant_id, reminder_id, lead_id,
    previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id,
    reason, batch_id, assigned_at, act_operator_id
) VALUES (
    $1, $2, $3, $4,
    $5, $6, $7,
    $8, sqlc.narg('batch_id')::uuid, $9, sqlc.narg('act_operator_id')::uuid
);

-- name: ListReminderAssignmentsByLead :many
-- A lead's reminder moves, newest first, keyset on (assigned_at, id) per ADR 0038. LIMIT is
-- page_size + 1 (peek one extra).
SELECT id, tenant_id, reminder_id, lead_id,
       previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id,
       reason, batch_id, assigned_at, act_operator_id
FROM   crm.reminder_assignment_history
WHERE  tenant_id = $1
  AND  lead_id = $2
  AND  (sqlc.narg('cursor_assigned_at')::timestamptz IS NULL OR
        (assigned_at, id) < (sqlc.narg('cursor_assigned_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY assigned_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;
