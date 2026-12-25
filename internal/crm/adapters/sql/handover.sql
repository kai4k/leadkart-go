-- The reads of a leaver's hand-over of leads (ADR 0077, common/handover): each one statement, each
-- with its own plan gate (handover_reads_explain_integration_test.go). Every statement names the
-- company explicitly so its index serves it under RLS.

-- name: HandoverLeadLoads :many
-- The load of every auto-assign candidate in one read (LVR-M5): the open (non-terminal) leads each
-- holds (idx_crm_leads_tenant_assignee) and when a lead was last given to them, from the assignment
-- history (idx_assignment_history_tenant_assignee_assigned), the definition the Tasks twin uses too.
SELECT c.member::uuid AS member_id,
       (SELECT count(*)
        FROM   crm.crm_leads l
        WHERE  l.tenant_id = sqlc.arg('tenant_id')::uuid
          AND  l.assignee_membership_id = c.member
          AND  l.stage NOT IN ('converted', 'lost')
          AND  l.stage <> 'merged')::bigint AS open_leads,
       (SELECT h.assigned_at
        FROM   crm.assignment_history h
        WHERE  h.tenant_id = sqlc.arg('tenant_id')::uuid
          AND  h.assignee_membership_id = c.member
        ORDER  BY h.assigned_at DESC
        LIMIT  1)::timestamptz AS last_assigned_at
FROM   unnest(sqlc.arg('members')::uuid[]) AS c(member);

-- name: HandoverLeadBatch :one
-- What the hand-over moved so far (LVR-I5): its history rows that took a lead from the leaver, and the
-- receiver of the first of them among the plan's receivers (a redelivery reuses it, never re-picks).
-- idx_assignment_history_tenant_batch finds the batch's rows.
SELECT count(*)::bigint AS moved,
       ((array_agg(assignee_membership_id ORDER BY assigned_at, id)
           FILTER (WHERE assignee_membership_id = ANY(sqlc.arg('receivers')::uuid[])))[1])::uuid AS first_receiver
FROM   crm.assignment_history
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  batch_id = sqlc.arg('batch_id')::uuid
  AND  previous_assignee_membership_id = sqlc.arg('from_member')::uuid;

-- name: HandoverRemindersOnOthersLeads :many
-- The leaver's pending reminders on a lead someone else holds (LVR-I7), with that lead's holder: they
-- follow the lead's owner. No cursor: every reminder read is moved (or has changed since), so it drops
-- out of the next page. idx_crm_reminders_pending_assignee_due reads the leaver's pending reminders in
-- its own order; each lead by its key.
SELECT r.id, l.assignee_membership_id
FROM   crm.reminders r
JOIN   crm.crm_leads l ON l.id = r.lead_id AND l.tenant_id = r.tenant_id
WHERE  r.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  r.state = 'pending'
  AND  r.assigned_to_membership_id = sqlc.arg('member')::uuid
  AND  l.assignee_membership_id IS NOT NULL
  AND  l.assignee_membership_id <> sqlc.arg('member')::uuid
ORDER  BY r.due_at, r.id
LIMIT  sqlc.arg('page_size')::int;

-- name: HandoverRemindersLeftOnOthersLeads :one
-- What stayed with the leaver besides their leads (counted with CountCrmLeadsByStageForAssignee): their
-- pending reminders on a lead someone else holds or nobody does (LVR-I7: counted, never silently
-- dropped). idx_crm_reminders_pending_assignee_due, each lead by its key.
SELECT count(*)::bigint
FROM   crm.reminders r
JOIN   crm.crm_leads l ON l.id = r.lead_id AND l.tenant_id = r.tenant_id
WHERE  r.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  r.state = 'pending'
  AND  r.assigned_to_membership_id = sqlc.arg('member')::uuid
  AND  l.assignee_membership_id IS DISTINCT FROM (sqlc.arg('member')::uuid);
