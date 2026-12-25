-- CRM module — the Home's manager widgets (PBI-37): counts over open leads and overdue reminders,
-- under the same scope predicate as the lead and follow-up lists they drill into (the members of the
-- caller's scope, plus the unassigned pool when owner_pool is set).

-- name: HomeTeamOverdue :many
-- Overdue pending reminders per assignee, worst first; total counts them all.
SELECT r.assigned_to_membership_id AS member, (count(*))::bigint AS n,
       (sum(count(*)) OVER ())::bigint AS total
FROM   crm.reminders r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.state = 'pending'
AND    r.due_at < sqlc.arg('now')::timestamptz
AND    (NOT sqlc.arg('owner_restricted')::bool OR r.lead_id IN (
           SELECT l.id FROM crm.crm_leads l
           WHERE  l.tenant_id = sqlc.arg('tenant_id')
           AND    (l.assignee_membership_id = ANY(sqlc.narg('owner_members')::uuid[])
                   OR (sqlc.arg('owner_pool')::bool AND l.assignee_membership_id IS NULL))))
GROUP  BY r.assigned_to_membership_id
ORDER  BY count(*) DESC, r.assigned_to_membership_id
LIMIT  sqlc.arg('row_limit');

-- name: HomeLeadPool :one
SELECT (count(*))::bigint AS n,
       (count(*) FILTER (WHERE created_at >= sqlc.arg('day_start')::timestamptz))::bigint AS new_today,
       min(created_at)::timestamptz AS oldest
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    stage IN ('new', 'contacted', 'interested', 'negotiation')
AND    assignee_membership_id IS NULL;

-- name: HomeHotNotCalled :many
-- Never-called first, then the longest without a call; total counts them all.
SELECT id, contact_name, city, stage, last_contacted_at, (count(*) OVER ())::bigint AS total
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    stage IN ('new', 'contacted', 'interested', 'negotiation')
AND    temperature = 'hot'
AND    (last_contacted_at IS NULL OR last_contacted_at < sqlc.arg('before')::timestamptz)
AND    (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.narg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
ORDER  BY last_contacted_at NULLS FIRST, id
LIMIT  sqlc.arg('row_limit');

-- name: HomeLeadLoad :many
-- Open leads per assignee, the heaviest first; total counts every assigned open lead.
SELECT assignee_membership_id AS member, (count(*))::bigint AS n, (sum(count(*)) OVER ())::bigint AS total
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    stage IN ('new', 'contacted', 'interested', 'negotiation')
AND    assignee_membership_id IS NOT NULL
AND    (NOT sqlc.arg('owner_restricted')::bool OR assignee_membership_id = ANY(sqlc.narg('owner_members')::uuid[]))
GROUP  BY assignee_membership_id
ORDER  BY count(*) DESC, assignee_membership_id
LIMIT  sqlc.arg('row_limit');

-- name: HomePipelineOpen :many
SELECT stage, (count(*))::bigint AS n
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    stage IN ('new', 'contacted', 'interested', 'negotiation')
AND    (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.narg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL))
GROUP  BY stage;

-- name: HomePipelineClosed :one
SELECT (count(*) FILTER (WHERE converted_at >= sqlc.arg('from_at')::timestamptz AND converted_at < sqlc.arg('until')::timestamptz))::bigint AS converted,
       (count(*) FILTER (WHERE lost_at >= sqlc.arg('from_at')::timestamptz AND lost_at < sqlc.arg('until')::timestamptz))::bigint AS lost
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (converted_at >= sqlc.arg('from_at')::timestamptz OR lost_at >= sqlc.arg('from_at')::timestamptz)
AND    (NOT sqlc.arg('owner_restricted')::bool
        OR assignee_membership_id = ANY(sqlc.narg('owner_members')::uuid[])
        OR (sqlc.arg('owner_pool')::bool AND assignee_membership_id IS NULL));
