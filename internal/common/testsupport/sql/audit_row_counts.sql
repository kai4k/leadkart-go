-- Test-support reads of common.audit_log_entry (ADR 0004: tests go through sqlc too).
-- Used by internal/common/audit/audittest and the messaging tests; never by production code.

-- name: CountSucceededAuditByAction :one
SELECT count(*) FROM common.audit_log_entry
WHERE  action = @action
  AND  succeeded = true;

-- name: CountAuditByAction :one
SELECT count(*) FROM common.audit_log_entry
WHERE  action = @action;

-- name: CountFailedAuditByAction :one
SELECT count(*) FROM common.audit_log_entry
WHERE  action = @action
  AND  succeeded = false;

-- name: CountAuditByActionPayload :one
SELECT count(*) FROM common.audit_log_entry
WHERE  action = @action
  AND  payload @> @payload::jsonb;

-- name: CountActorlessSucceededAuditByExactPayload :one
SELECT count(*) FROM common.audit_log_entry
WHERE  action = @action
  AND  user_id IS NULL
  AND  succeeded
  AND  payload = @payload::jsonb;

-- name: FirstAuditRowByAction :one
SELECT user_id, succeeded, failure_reason, payload FROM common.audit_log_entry
WHERE  action = @action
LIMIT  1;

-- name: AuditActFieldsByAction :one
SELECT act_operator_id, act_session_id, act_reason FROM common.audit_log_entry
WHERE  action = @action;
