-- name: InsertAttendanceDay :exec
INSERT INTO people.attendance_days
    (id, tenant_id, membership_id, business_date, started_at, ended_at, late_minutes, worked_minutes, start_note, end_note)
VALUES
    (@id, @tenant_id, @membership_id, @business_date, @started_at, sqlc.narg('ended_at'), @late_minutes, @worked_minutes, @start_note, @end_note);

-- name: GetAttendanceDay :one
SELECT id, tenant_id, membership_id, business_date, started_at, ended_at, late_minutes, worked_minutes, start_note, end_note
FROM people.attendance_days WHERE tenant_id = @tenant_id AND id = @id;

-- name: GetAttendanceDayForUpdate :one
SELECT id, tenant_id, membership_id, business_date, started_at, ended_at, late_minutes, worked_minutes, start_note, end_note
FROM people.attendance_days WHERE tenant_id = @tenant_id AND id = @id FOR UPDATE;

-- name: GetAttendanceDayByMemberDate :one
SELECT id, tenant_id, membership_id, business_date, started_at, ended_at, late_minutes, worked_minutes, start_note, end_note
FROM people.attendance_days
WHERE tenant_id = @tenant_id AND membership_id = @membership_id AND business_date = @business_date;

-- name: UpdateAttendanceDay :exec
UPDATE people.attendance_days
SET started_at = @started_at, late_minutes = @late_minutes, ended_at = sqlc.narg('ended_at'), worked_minutes = @worked_minutes, end_note = @end_note
WHERE tenant_id = @tenant_id AND id = @id;

-- name: ListAttendanceDaysNewestFirst :many
SELECT id, tenant_id, membership_id, business_date, started_at, ended_at, late_minutes, worked_minutes, start_note, end_note
FROM people.attendance_days
WHERE tenant_id = sqlc.arg('tenant_id') AND membership_id = sqlc.arg('membership_id')
  AND business_date BETWEEN sqlc.arg('from_date') AND sqlc.arg('to_date')
  AND (sqlc.narg('before')::date IS NULL OR business_date < sqlc.narg('before')::date)
ORDER BY business_date DESC
LIMIT sqlc.arg('page_size');

-- name: ListAttendanceDaysOldestFirst :many
SELECT id, tenant_id, membership_id, business_date, started_at, ended_at, late_minutes, worked_minutes, start_note, end_note
FROM people.attendance_days
WHERE tenant_id = sqlc.arg('tenant_id') AND membership_id = sqlc.arg('membership_id')
  AND business_date BETWEEN sqlc.arg('from_date') AND sqlc.arg('to_date')
  AND (sqlc.narg('after')::date IS NULL OR business_date > sqlc.narg('after')::date)
ORDER BY business_date
LIMIT sqlc.arg('page_size');

-- name: ListAttendanceDaysBetween :many
SELECT id, tenant_id, membership_id, business_date, started_at, ended_at, late_minutes, worked_minutes, start_note, end_note
FROM people.attendance_days
WHERE tenant_id = @tenant_id AND business_date BETWEEN @from_date AND @to_date;
