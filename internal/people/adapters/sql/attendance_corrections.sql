-- name: InsertAttendanceCorrection :exec
INSERT INTO people.attendance_corrections
    (id, tenant_id, membership_id, business_date, start_at, end_at, reason, state, requested_by, requested_at,
     manager_at_request, decided_by, decided_at, decision_reason)
VALUES
    (@id, @tenant_id, @membership_id, @business_date, sqlc.narg('start_at'), sqlc.narg('end_at'), @reason, @state, @requested_by, @requested_at,
     sqlc.narg('manager_at_request'), sqlc.narg('decided_by'), sqlc.narg('decided_at'), @decision_reason);

-- name: GetAttendanceCorrection :one
SELECT id, tenant_id, membership_id, business_date, start_at, end_at, reason, state, requested_by, requested_at,
       manager_at_request, decided_by, decided_at, decision_reason
FROM people.attendance_corrections WHERE tenant_id = @tenant_id AND id = @id;

-- name: GetAttendanceCorrectionForUpdate :one
SELECT id, tenant_id, membership_id, business_date, start_at, end_at, reason, state, requested_by, requested_at,
       manager_at_request, decided_by, decided_at, decision_reason
FROM people.attendance_corrections WHERE tenant_id = @tenant_id AND id = @id FOR UPDATE;

-- name: UpdateAttendanceCorrection :exec
UPDATE people.attendance_corrections
SET state = @state, decided_by = sqlc.narg('decided_by'), decided_at = sqlc.narg('decided_at'), decision_reason = @decision_reason
WHERE tenant_id = @tenant_id AND id = @id;

-- name: ListAttendanceCorrectionsByRequested :many
SELECT id, tenant_id, membership_id, business_date, start_at, end_at, reason, state, requested_by, requested_at,
       manager_at_request, decided_by, decided_at, decision_reason
FROM people.attendance_corrections
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
  AND (sqlc.narg('state')::text IS NULL OR state = sqlc.narg('state')::text)
  AND (sqlc.narg('from_date')::date IS NULL OR business_date >= sqlc.narg('from_date')::date)
  AND (sqlc.narg('to_date')::date IS NULL OR business_date <= sqlc.narg('to_date')::date)
  AND (sqlc.narg('before_at')::timestamptz IS NULL
       OR (requested_at, id) < (sqlc.narg('before_at')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY requested_at DESC, id DESC
LIMIT sqlc.arg('page_size');

-- name: ListAttendanceCorrectionsByDate :many
SELECT id, tenant_id, membership_id, business_date, start_at, end_at, reason, state, requested_by, requested_at,
       manager_at_request, decided_by, decided_at, decision_reason
FROM people.attendance_corrections
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('members')::uuid[] IS NULL OR membership_id = ANY (sqlc.narg('members')::uuid[]))
  AND (sqlc.narg('state')::text IS NULL OR state = sqlc.narg('state')::text)
  AND (sqlc.narg('from_date')::date IS NULL OR business_date >= sqlc.narg('from_date')::date)
  AND (sqlc.narg('to_date')::date IS NULL OR business_date <= sqlc.narg('to_date')::date)
  AND (sqlc.narg('before_date')::date IS NULL
       OR (business_date, id) < (sqlc.narg('before_date')::date, sqlc.narg('before_id')::uuid))
ORDER BY business_date DESC, id DESC
LIMIT sqlc.arg('page_size');
