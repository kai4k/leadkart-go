-- CRM module — the reads behind the Home's follow-ups and next visit (web contract A-1): the
-- CALLER's own pending reminders. Read-only, tenant-scoped by RLS and by the tenant_id
-- predicate; every statement walks idx_crm_reminders_pending_assignee_due (tenant, assignee,
-- due_at) up to the end of today, a person's own open backlog.

-- name: HomeReminderCounts :one
-- How many pending reminders are due by the end of today (the overdue included), and how
-- many of those were due before the cut-off (over a day late).
SELECT (count(*))::bigint AS due_today,
       (count(*) FILTER (WHERE due_at < sqlc.arg('cutoff')::timestamptz))::bigint AS overdue_over_24h
FROM   crm.reminders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    assigned_to_membership_id = sqlc.arg('assignee')::uuid
AND    state = 'pending'
AND    due_at < sqlc.arg('day_end')::timestamptz;

-- name: HomeReminderRows :many
-- The earliest-due few of them, each with its lead. The lead is a probe of its key (`ld.id =
-- r.lead_id LIMIT 1`, exact: id is the key) with the company checked outside it: joined on the
-- company (`l.tenant_id = r.tenant_id`), a generic plan priced the company at 1 / n_distinct(tenant_id)
-- of the table (about one lead beside a long tail of small companies) and walked the company's leads
-- once per reminder (lane CR). The LIMIT keeps the probe a probe: the planner can neither flatten it
-- into a join nor push the company into it. The answer is the join's: the reminder's own company is the
-- asked one, so `l.tenant_id = $tenant` is `l.tenant_id = r.tenant_id`.
SELECT r.id, r.lead_id, r.notes, r.due_at,
       l.contact_name, l.district, l.city, l.stage, l.temperature
FROM   crm.reminders r
CROSS  JOIN LATERAL (SELECT ld.tenant_id, ld.contact_name, ld.district, ld.city, ld.stage, ld.temperature
                     FROM   crm.crm_leads ld
                     WHERE  ld.id = r.lead_id
                     LIMIT  1) l
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    l.tenant_id = sqlc.arg('tenant_id')::uuid
AND    r.assigned_to_membership_id = sqlc.arg('assignee')::uuid
AND    r.state = 'pending'
AND    r.due_at < sqlc.arg('day_end')::timestamptz
ORDER  BY r.due_at, r.id
LIMIT  sqlc.arg('row_limit');

-- name: HomeNextReminder :many
-- The next one from now to the end of today, its lead probed by key as HomeReminderRows.
SELECT r.id, r.lead_id, r.notes, r.due_at,
       l.contact_name, l.district, l.city, l.stage, l.temperature
FROM   crm.reminders r
CROSS  JOIN LATERAL (SELECT ld.tenant_id, ld.contact_name, ld.district, ld.city, ld.stage, ld.temperature
                     FROM   crm.crm_leads ld
                     WHERE  ld.id = r.lead_id
                     LIMIT  1) l
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    l.tenant_id = sqlc.arg('tenant_id')::uuid
AND    r.assigned_to_membership_id = sqlc.arg('assignee')::uuid
AND    r.state = 'pending'
AND    r.due_at >= sqlc.arg('now')::timestamptz
AND    r.due_at <  sqlc.arg('day_end')::timestamptz
ORDER  BY r.due_at, r.id
LIMIT  1;
