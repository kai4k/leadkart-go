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
-- The earliest-due few of them, each with its lead (a primary-key lookup per row).
SELECT r.id, r.lead_id, r.notes, r.due_at,
       l.contact_name, l.district, l.city, l.stage, l.temperature
FROM   crm.reminders r
JOIN   crm.crm_leads l ON l.id = r.lead_id AND l.tenant_id = r.tenant_id
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.assigned_to_membership_id = sqlc.arg('assignee')::uuid
AND    r.state = 'pending'
AND    r.due_at < sqlc.arg('day_end')::timestamptz
ORDER  BY r.due_at, r.id
LIMIT  sqlc.arg('row_limit');

-- name: HomeNextReminder :many
-- The next one from now to the end of today.
SELECT r.id, r.lead_id, r.notes, r.due_at,
       l.contact_name, l.district, l.city, l.stage, l.temperature
FROM   crm.reminders r
JOIN   crm.crm_leads l ON l.id = r.lead_id AND l.tenant_id = r.tenant_id
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.assigned_to_membership_id = sqlc.arg('assignee')::uuid
AND    r.state = 'pending'
AND    r.due_at >= sqlc.arg('now')::timestamptz
AND    r.due_at <  sqlc.arg('day_end')::timestamptz
ORDER  BY r.due_at, r.id
LIMIT  1;
