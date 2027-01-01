-- Recurring task series (PBI-31).

-- name: InsertTaskSeries :exec
INSERT INTO tasks.task_series (
    id, tenant_id, title, description, type, priority, assignee_membership_id, review_required, reviewer_membership_id,
    recurrence, weekdays, month_day, due_minute, starts_on, ends_on, next_on, active, created_by_membership_id, created_at
) VALUES (
    sqlc.arg('id')::uuid, sqlc.arg('tenant_id')::uuid, sqlc.arg('title'), sqlc.arg('description'), sqlc.arg('type'),
    sqlc.arg('priority'), sqlc.arg('assignee_membership_id')::uuid, sqlc.arg('review_required'),
    sqlc.narg('reviewer_membership_id')::uuid, sqlc.arg('recurrence'), sqlc.arg('weekdays')::smallint[],
    sqlc.arg('month_day'), sqlc.arg('due_minute'), sqlc.arg('starts_on'), sqlc.narg('ends_on')::date,
    sqlc.arg('next_on'), sqlc.arg('active'), sqlc.arg('created_by_membership_id')::uuid, sqlc.arg('created_at')
);

-- name: GetTaskSeries :one
SELECT id, tenant_id, title, description, type, priority, assignee_membership_id, review_required, reviewer_membership_id,
       recurrence, weekdays, month_day, due_minute, starts_on, ends_on, next_on, active, paused_at, paused_by,
       created_by_membership_id, created_at, updated_at, title_key, version
FROM   tasks.task_series
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid AND id = sqlc.arg('id')::uuid;

-- name: GetTaskSeriesForUpdate :one
SELECT id, tenant_id, title, description, type, priority, assignee_membership_id, review_required, reviewer_membership_id,
       recurrence, weekdays, month_day, due_minute, starts_on, ends_on, next_on, active, paused_at, paused_by,
       created_by_membership_id, created_at, updated_at, title_key, version
FROM   tasks.task_series
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid AND id = sqlc.arg('id')::uuid
FOR UPDATE;

-- name: UpdateTaskSeries :exec
UPDATE tasks.task_series
SET    title = sqlc.arg('title'), description = sqlc.arg('description'), type = sqlc.arg('type'),
       priority = sqlc.arg('priority'), assignee_membership_id = sqlc.arg('assignee_membership_id')::uuid,
       review_required = sqlc.arg('review_required'), reviewer_membership_id = sqlc.narg('reviewer_membership_id')::uuid,
       recurrence = sqlc.arg('recurrence'), weekdays = sqlc.arg('weekdays')::smallint[], month_day = sqlc.arg('month_day'),
       due_minute = sqlc.arg('due_minute'), starts_on = sqlc.arg('starts_on'), ends_on = sqlc.narg('ends_on')::date,
       next_on = sqlc.arg('next_on'), active = sqlc.arg('active'), paused_at = sqlc.narg('paused_at')::timestamptz,
       paused_by = sqlc.narg('paused_by')::uuid, updated_at = now()
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid AND id = sqlc.arg('id')::uuid;

-- name: ListTaskSeriesByNext :many
-- Keyset on (next_on, id) over idx_tasks_series_next; the first page starts at -infinity.
SELECT id, tenant_id, title, description, type, priority, assignee_membership_id, review_required, reviewer_membership_id,
       recurrence, weekdays, month_day, due_minute, starts_on, ends_on, next_on, active, paused_at, paused_by,
       created_by_membership_id, created_at, updated_at, title_key, version
FROM   tasks.task_series
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  (sqlc.narg('active')::boolean IS NULL OR active = sqlc.narg('active')::boolean)
  AND  (cardinality(sqlc.arg('assignees')::uuid[]) = 0 OR assignee_membership_id = ANY(sqlc.arg('assignees')::uuid[]))
  AND  (sqlc.narg('visible')::uuid[] IS NULL OR assignee_membership_id = ANY(sqlc.narg('visible')::uuid[])
        OR created_by_membership_id = sqlc.narg('created_by')::uuid)
  AND  (next_on, id) > (sqlc.arg('after_next')::date, sqlc.arg('after_id')::uuid)
ORDER  BY next_on, id
LIMIT  sqlc.arg('page_size')::int;

-- name: ListTaskSeriesByTitle :many
-- Keyset on (title_key, id) over idx_tasks_series_title; the first page starts at ''.
SELECT id, tenant_id, title, description, type, priority, assignee_membership_id, review_required, reviewer_membership_id,
       recurrence, weekdays, month_day, due_minute, starts_on, ends_on, next_on, active, paused_at, paused_by,
       created_by_membership_id, created_at, updated_at, title_key, version
FROM   tasks.task_series
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  (sqlc.narg('active')::boolean IS NULL OR active = sqlc.narg('active')::boolean)
  AND  (cardinality(sqlc.arg('assignees')::uuid[]) = 0 OR assignee_membership_id = ANY(sqlc.arg('assignees')::uuid[]))
  AND  (sqlc.narg('visible')::uuid[] IS NULL OR assignee_membership_id = ANY(sqlc.narg('visible')::uuid[])
        OR created_by_membership_id = sqlc.narg('created_by')::uuid)
  AND  (title_key, id) > (sqlc.arg('after_title')::text COLLATE "C", sqlc.arg('after_id')::uuid)
ORDER  BY title_key, id
LIMIT  sqlc.arg('page_size')::int;

-- name: ListDueTaskSeries :many
-- The series scan (platform scope), over idx_tasks_series_due. as_of is the latest business day anywhere.
SELECT id, tenant_id, title, description, type, priority, assignee_membership_id, review_required, reviewer_membership_id,
       recurrence, weekdays, month_day, due_minute, starts_on, ends_on, next_on, active, paused_at, paused_by,
       created_by_membership_id, created_at, updated_at, title_key, version
FROM   tasks.task_series
WHERE  active
  AND  next_on <= sqlc.arg('as_of')::date
  AND  (ends_on IS NULL OR next_on <= ends_on)
ORDER  BY next_on, tenant_id, id
LIMIT  sqlc.arg('lim')::int;
