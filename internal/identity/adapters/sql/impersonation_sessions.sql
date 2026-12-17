-- Impersonation sessions (production lane Task 12): every statement runs under the platform scope
-- (adapters.ImpersonationStorePG). The clock is the caller's (sqlc.arg(now)), never the database's.

-- name: AddImpersonationSession :exec
-- A session already held is left as it is: putting back a session whose end rolled back is a no-op,
-- and an ended session is never reopened.
INSERT INTO identity.impersonation_sessions
    (id, operator_person_id, target_tenant_id, reason, operator_super_user, created_at, expires_at)
VALUES (sqlc.arg(id), sqlc.arg(operator_person_id), sqlc.arg(target_tenant_id), sqlc.arg(reason),
        sqlc.arg(operator_super_user), sqlc.arg(created_at), sqlc.arg(expires_at))
ON CONFLICT (id) DO NOTHING;

-- name: GetLiveImpersonationSession :one
SELECT id, operator_person_id, target_tenant_id, reason, operator_super_user, created_at, expires_at
FROM   identity.impersonation_sessions
WHERE  id = sqlc.arg(id)
  AND  ended_at IS NULL
  AND  expires_at > sqlc.arg(now)::timestamptz;

-- name: EndImpersonationSession :one
-- The atomic take: of two concurrent ends the second finds ended_at set and no row.
UPDATE identity.impersonation_sessions
SET    ended_at = sqlc.arg(now)::timestamptz, end_reason = sqlc.arg(end_reason)::text
WHERE  id = sqlc.arg(id)
  AND  ended_at IS NULL
RETURNING id, operator_person_id, target_tenant_id, reason, operator_super_user, created_at, expires_at;

-- name: ListLiveImpersonationSessionsByOperator :many
-- An operator holds a handful of open sessions at most (each lasts four hours at most).
SELECT id, operator_person_id, target_tenant_id, reason, operator_super_user, created_at, expires_at
FROM   identity.impersonation_sessions
WHERE  operator_person_id = sqlc.arg(operator_person_id)
  AND  ended_at IS NULL
  AND  expires_at > sqlc.arg(now)::timestamptz;

-- name: ListExpiredImpersonationSessions :many
-- The janitor's batch: open sessions past their expiry, oldest first; the next tick takes the rest.
SELECT id, operator_person_id, target_tenant_id, reason, operator_super_user, created_at, expires_at
FROM   identity.impersonation_sessions
WHERE  ended_at IS NULL
  AND  expires_at <= sqlc.arg(now)::timestamptz
ORDER  BY expires_at
LIMIT  sqlc.arg(row_limit)::int;
