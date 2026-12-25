-- name: InsertDailyReport :exec
INSERT INTO people.daily_reports
    (id, tenant_id, membership_id, business_date, notes, plan, state, reviews, created_at, updated_at)
VALUES
    (@id, @tenant_id, @membership_id, @business_date, @notes, @plan, @state, @reviews, @created_at, @updated_at);

-- name: GetDailyReport :one
SELECT id, tenant_id, membership_id, business_date, notes, plan, state, submitted_at, snapshot, reviews, created_at, updated_at
FROM people.daily_reports WHERE tenant_id = @tenant_id AND id = @id;

-- name: GetDailyReportForUpdate :one
SELECT id, tenant_id, membership_id, business_date, notes, plan, state, submitted_at, snapshot, reviews, created_at, updated_at
FROM people.daily_reports WHERE tenant_id = @tenant_id AND id = @id FOR UPDATE;

-- name: UpdateDailyReport :exec
UPDATE people.daily_reports
SET notes = @notes, plan = @plan, state = @state, submitted_at = sqlc.narg('submitted_at'),
    snapshot = sqlc.narg('snapshot'), reviews = @reviews, updated_at = @updated_at
WHERE tenant_id = @tenant_id AND id = @id;

-- name: ListDailyReportsByDateDesc :many
SELECT id, tenant_id, membership_id, business_date, notes, plan, state, submitted_at, snapshot, reviews, created_at, updated_at
FROM people.daily_reports
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
  AND (sqlc.narg('state')::text IS NULL OR state = sqlc.narg('state')::text)
  AND (sqlc.narg('from_date')::date IS NULL OR business_date >= sqlc.narg('from_date')::date)
  AND (sqlc.narg('to_date')::date IS NULL OR business_date <= sqlc.narg('to_date')::date)
  AND (sqlc.narg('after_date')::date IS NULL
       OR (business_date, id) < (sqlc.narg('after_date')::date, sqlc.narg('after_id')::uuid))
ORDER BY business_date DESC, id DESC
LIMIT sqlc.arg('page_size');

-- name: ListDailyReportsByDateAsc :many
SELECT id, tenant_id, membership_id, business_date, notes, plan, state, submitted_at, snapshot, reviews, created_at, updated_at
FROM people.daily_reports
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
  AND (sqlc.narg('state')::text IS NULL OR state = sqlc.narg('state')::text)
  AND (sqlc.narg('from_date')::date IS NULL OR business_date >= sqlc.narg('from_date')::date)
  AND (sqlc.narg('to_date')::date IS NULL OR business_date <= sqlc.narg('to_date')::date)
  AND (sqlc.narg('after_date')::date IS NULL
       OR (business_date, id) > (sqlc.narg('after_date')::date, sqlc.narg('after_id')::uuid))
ORDER BY business_date, id
LIMIT sqlc.arg('page_size');

-- name: ListDailyReportsBySubmitted :many
SELECT id, tenant_id, membership_id, business_date, notes, plan, state, submitted_at, snapshot, reviews, created_at, updated_at
FROM people.daily_reports
WHERE tenant_id = sqlc.arg('tenant_id')
  AND submitted_at IS NOT NULL
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
  AND (sqlc.narg('state')::text IS NULL OR state = sqlc.narg('state')::text)
  AND (sqlc.narg('from_date')::date IS NULL OR business_date >= sqlc.narg('from_date')::date)
  AND (sqlc.narg('to_date')::date IS NULL OR business_date <= sqlc.narg('to_date')::date)
  AND (sqlc.narg('after_at')::timestamptz IS NULL
       OR (submitted_at, id) < (sqlc.narg('after_at')::timestamptz, sqlc.narg('after_id')::uuid))
ORDER BY submitted_at DESC, id DESC
LIMIT sqlc.arg('page_size');

-- name: ListDailyReportsBetween :many
SELECT id, tenant_id, membership_id, business_date, notes, plan, state, submitted_at, snapshot, reviews, created_at, updated_at
FROM people.daily_reports
WHERE tenant_id = @tenant_id AND business_date >= @from_date::date AND business_date <= @to_date::date
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]));

-- name: ListReportRequiredTenants :many
SELECT tenant_id FROM people.workday_policies WHERE report_mode = 'required' ORDER BY tenant_id;

-- name: InsertReportDueSent :execrows
INSERT INTO people.report_due_sent (tenant_id, membership_id, business_date, sent_at)
VALUES (@tenant_id, @membership_id, @business_date, @sent_at)
ON CONFLICT DO NOTHING;

-- name: CountPendingDecisions :one
SELECT
    (SELECT count(*) FROM people.leave_requests l
      WHERE l.tenant_id = sqlc.arg('tenant_id') AND l.state = 'pending'
        AND l.membership_id = ANY (sqlc.arg('leave_members')::uuid[])) AS leave_to_decide,
    (SELECT count(*) FROM people.attendance_corrections c
      WHERE c.tenant_id = sqlc.arg('tenant_id') AND c.state = 'pending'
        AND c.membership_id = ANY (sqlc.arg('correction_members')::uuid[])) AS corrections_to_decide,
    (SELECT count(*) FROM people.daily_reports d
      WHERE d.tenant_id = sqlc.arg('tenant_id') AND d.state = 'submitted'
        AND d.membership_id = ANY (sqlc.arg('report_members')::uuid[])) AS reports_to_review;
