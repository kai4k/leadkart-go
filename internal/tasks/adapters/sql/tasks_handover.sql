-- The reads of a leaver's hand-over of open tasks (ADR 0077, common/handover): each one statement,
-- each with its own plan gate (handover_reads_explain_integration_test.go). Every statement names the
-- company explicitly so its index serves it under RLS.

-- name: HandoverTaskLoads :many
-- The load of every auto-assign candidate in one read (LVR-M5): the open tasks each holds
-- (idx_tasks_assignee_due) and when a task was last given to them, from the assignment history
-- (idx_work_item_assignment_history_assignee_assigned), the definition the CRM twin uses too.
SELECT c.member::uuid AS member_id,
       (SELECT count(*)
        FROM   tasks.work_items w
        WHERE  w.tenant_id = sqlc.arg('tenant_id')::uuid
          AND  w.assigned_to_membership_id = c.member
          AND  NOT w.is_deleted
          AND  w.state IN ('pending', 'in_progress', 'in_review', 'overdue'))::bigint AS open_tasks,
       (SELECT h.assigned_at
        FROM   tasks.work_item_assignment_history h
        WHERE  h.tenant_id = sqlc.arg('tenant_id')::uuid
          AND  h.assignee_membership_id = c.member
        ORDER  BY h.assigned_at DESC
        LIMIT  1)::timestamptz AS last_assigned_at
FROM   unnest(sqlc.arg('members')::uuid[]) AS c(member);

-- name: HandoverTaskBatch :one
-- What the hand-over moved so far (LVR-I5): its history rows that took a task from the leaver, and the
-- receiver of the first of them among the plan's receivers (a redelivery reuses it, never re-picks;
-- a task that followed its lead's owner is never that receiver). idx_work_item_assignment_history_tenant_batch.
SELECT count(*)::bigint AS moved,
       ((array_agg(assignee_membership_id ORDER BY assigned_at, id)
           FILTER (WHERE assignee_membership_id = ANY(sqlc.arg('receivers')::uuid[])))[1])::uuid AS first_receiver
FROM   tasks.work_item_assignment_history
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  batch_id = sqlc.arg('batch_id')::uuid
  AND  previous_assignee_membership_id = sqlc.arg('from_member')::uuid;

-- name: HandoverTasksOnOthersLeads :many
-- The leaver's open tasks on a lead someone else holds (LVR-I7), with that lead's owner of record
-- (tasks.lead_owner): they follow it. A task on a lead the leaver still holds is the lead's own move's.
-- No cursor: every task read is moved (or has changed since), so it drops out of the next page.
-- idx_tasks_assignee_due reads the leaver's open tasks in its own order; each owner by its key.
SELECT w.id, o.assignee_membership_id
FROM   tasks.work_items w
JOIN   tasks.lead_owner o ON o.tenant_id = w.tenant_id AND o.lead_id = w.lead_id
WHERE  w.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  w.assigned_to_membership_id = sqlc.arg('member')::uuid
  AND  NOT w.is_deleted
  AND  w.state IN ('pending', 'in_progress', 'in_review', 'overdue')
  AND  o.assignee_membership_id <> sqlc.arg('member')::uuid
ORDER  BY w.due_at, w.id
LIMIT  sqlc.arg('page_size')::int;

-- name: HandoverTasksLeftWith :one
-- What stayed with the leaver that this job answers for (LVR-M3: a COUNT, never one page): open tasks
-- on no lead, and open tasks on a lead someone else holds or whose owner is not known. A task on a lead
-- the leaver still holds follows that lead and is counted with the leads.
SELECT count(*)::bigint
FROM   tasks.work_items w
LEFT   JOIN tasks.lead_owner o ON o.tenant_id = w.tenant_id AND o.lead_id = w.lead_id
WHERE  w.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  w.assigned_to_membership_id = sqlc.arg('member')::uuid
  AND  NOT w.is_deleted
  AND  w.state IN ('pending', 'in_progress', 'in_review', 'overdue')
  AND  (w.lead_id IS NULL OR o.assignee_membership_id IS DISTINCT FROM (sqlc.arg('member')::uuid));
