-- The CRM reports (PBI-35). A merged lead is its survivor and is never counted.

-- name: ListReportLeads :many
SELECT id, assignee_membership_id, source_purchase_id, import_id, stage, temperature, created_at, last_contacted_at,
       contacted_at, interested_at, negotiation_at, converted_at, converted_from_stage, lost_at, lost_by_membership_id, lost_reason_code
FROM   crm.crm_leads
WHERE  tenant_id = @tenant_id
  AND  stage <> 'merged'
  AND  (sqlc.narg('assignees')::text[] IS NULL OR COALESCE(assignee_membership_id::text, '') = ANY (sqlc.narg('assignees')::text[]))
  AND  (sqlc.narg('reps')::text[] IS NULL OR assignee_membership_id::text = ANY (sqlc.narg('reps')::text[]))
  AND  (sqlc.narg('source')::text IS NULL OR sqlc.narg('source')::text = CASE
            WHEN source_purchase_id IS NOT NULL THEN 'purchased'
            WHEN import_id IS NOT NULL THEN 'imported'
            ELSE 'manual' END)
  AND  (sqlc.narg('state_code')::text IS NULL OR state_code = sqlc.narg('state_code')::text)
  AND  (sqlc.narg('stage')::text IS NULL OR stage = sqlc.narg('stage')::text)
  AND  (sqlc.narg('temperature')::text IS NULL OR temperature = sqlc.narg('temperature')::text)
  AND  (NOT @open_only::bool OR stage NOT IN ('converted', 'lost'))
  AND  (sqlc.narg('created_from')::timestamptz IS NULL OR created_at >= sqlc.narg('created_from')::timestamptz)
  AND  (sqlc.narg('created_before')::timestamptz IS NULL OR created_at < sqlc.narg('created_before')::timestamptz)
  AND  (sqlc.narg('lost_from')::timestamptz IS NULL OR lost_at >= sqlc.narg('lost_from')::timestamptz)
  AND  (sqlc.narg('lost_before')::timestamptz IS NULL OR lost_at < sqlc.narg('lost_before')::timestamptz)
ORDER  BY created_at, id;

-- name: CountCallsByHour :many
SELECT EXTRACT(ISODOW FROM (logged_at AT TIME ZONE 'UTC') + make_interval(mins => @offset_minutes::int))::int AS weekday,
       EXTRACT(HOUR FROM (logged_at AT TIME ZONE 'UTC') + make_interval(mins => @offset_minutes::int))::int AS hour,
       outcome, count(*) AS calls
FROM   crm.call_logs
WHERE  tenant_id = @tenant_id
  AND  logged_at >= @logged_from AND logged_at < @logged_before
  AND  (sqlc.narg('loggers')::uuid[] IS NULL OR logged_by_membership_id = ANY (sqlc.narg('loggers')::uuid[]))
  AND  (sqlc.narg('reps')::uuid[] IS NULL OR logged_by_membership_id = ANY (sqlc.narg('reps')::uuid[]))
  AND  (sqlc.narg('outcomes')::text[] IS NULL OR outcome = ANY (sqlc.narg('outcomes')::text[]))
GROUP  BY 1, 2, 3
ORDER  BY 1, 2, 3;

-- name: ListCompanyCallsNewest :many
SELECT c.id, c.lead_id, l.contact_name AS lead_name, c.outcome, c.notes, c.logged_by_membership_id, c.logged_at,
       -- the caller may read the lead the call is on now: the survivor, if it was merged
       COALESCE(NOT @scoped::bool OR s.assignee_membership_id = ANY (@lead_members::uuid[])
                OR (@lead_pool::bool AND s.assignee_membership_id IS NULL), false)::bool AS lead_visible
FROM   crm.call_logs c
JOIN   crm.crm_leads l ON l.tenant_id = c.tenant_id AND l.id = c.lead_id
JOIN   crm.crm_leads s ON s.tenant_id = l.tenant_id AND s.id = COALESCE(l.merged_into_id, l.id)
WHERE  c.tenant_id = @tenant_id
  AND  c.logged_at >= @logged_from AND c.logged_at < @logged_before
  AND  (sqlc.narg('loggers')::uuid[] IS NULL OR c.logged_by_membership_id = ANY (sqlc.narg('loggers')::uuid[]))
  AND  (sqlc.narg('outcome')::text IS NULL OR c.outcome = sqlc.narg('outcome')::text)
  AND  (sqlc.narg('lead_id')::uuid IS NULL OR c.lead_id = sqlc.narg('lead_id')::uuid)
  AND  (sqlc.narg('cursor_logged_at')::timestamptz IS NULL
        OR (c.logged_at, c.id) < (sqlc.narg('cursor_logged_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY c.logged_at DESC, c.id DESC
LIMIT  sqlc.arg('page_size');

-- name: ListCompanyCallsOldest :many
SELECT c.id, c.lead_id, l.contact_name AS lead_name, c.outcome, c.notes, c.logged_by_membership_id, c.logged_at,
       -- the caller may read the lead the call is on now: the survivor, if it was merged
       COALESCE(NOT @scoped::bool OR s.assignee_membership_id = ANY (@lead_members::uuid[])
                OR (@lead_pool::bool AND s.assignee_membership_id IS NULL), false)::bool AS lead_visible
FROM   crm.call_logs c
JOIN   crm.crm_leads l ON l.tenant_id = c.tenant_id AND l.id = c.lead_id
JOIN   crm.crm_leads s ON s.tenant_id = l.tenant_id AND s.id = COALESCE(l.merged_into_id, l.id)
WHERE  c.tenant_id = @tenant_id
  AND  c.logged_at >= @logged_from AND c.logged_at < @logged_before
  AND  (sqlc.narg('loggers')::uuid[] IS NULL OR c.logged_by_membership_id = ANY (sqlc.narg('loggers')::uuid[]))
  AND  (sqlc.narg('outcome')::text IS NULL OR c.outcome = sqlc.narg('outcome')::text)
  AND  (sqlc.narg('lead_id')::uuid IS NULL OR c.lead_id = sqlc.narg('lead_id')::uuid)
  AND  (sqlc.narg('cursor_logged_at')::timestamptz IS NULL
        OR (c.logged_at, c.id) > (sqlc.narg('cursor_logged_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY c.logged_at, c.id
LIMIT  sqlc.arg('page_size');
