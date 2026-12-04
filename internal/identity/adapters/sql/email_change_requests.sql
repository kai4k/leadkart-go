-- Email-change request queries (ADR 0078). identity.email_change_requests is RLS+FORCE: a tenant
-- transaction sees its company's rows, a platform transaction every company's. One pending request
-- per person (uq_email_change_requests_pending); the adapter maps its 23505 to
-- emailchange.ErrPendingExists. Every read lists the table's columns in table order, so sqlc
-- answers the one model row (db.IdentityEmailChangeRequest).

-- name: InsertEmailChangeRequest :exec
INSERT INTO identity.email_change_requests (
    id, tenant_id, created_by_membership_id, person_id, current_email, new_email, reason,
    approver, state, created_at, updated_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('created_by_membership_id'), sqlc.arg('person_id'),
    sqlc.arg('current_email'), sqlc.arg('new_email'), sqlc.arg('reason'), sqlc.arg('approver'), 'pending',
    sqlc.arg('created_at'), sqlc.arg('created_at')
);

-- name: GetEmailChangeRequestByID :one
SELECT id, tenant_id, created_by_membership_id, person_id, current_email, new_email, reason, approver, state,
       decided_by_membership_id, decided_by_operator_id, decided_at, decision_reason, cancel_cause,
       created_at, updated_at
FROM   identity.email_change_requests
WHERE  id = $1;

-- name: GetEmailChangeRequestByIDForUpdate :one
-- The writer load (UpdateByID): every writer of one request serialises on its row lock.
SELECT id, tenant_id, created_by_membership_id, person_id, current_email, new_email, reason, approver, state,
       decided_by_membership_id, decided_by_operator_id, decided_at, decision_reason, cancel_cause,
       created_at, updated_at
FROM   identity.email_change_requests
WHERE  id = $1
FOR NO KEY UPDATE;

-- name: GetPendingEmailChangeRequestForPerson :one
SELECT id, tenant_id, created_by_membership_id, person_id, current_email, new_email, reason, approver, state,
       decided_by_membership_id, decided_by_operator_id, decided_at, decision_reason, cancel_cause,
       created_at, updated_at
FROM   identity.email_change_requests
WHERE  person_id = $1 AND state = 'pending';

-- name: UpdateEmailChangeRequestDecision :exec
-- The decision, and the approver: a pending company request moves to staff when its requester
-- comes to hold a rank only staff decide (re-review 2 RR2-M5).
UPDATE identity.email_change_requests
SET    state                    = sqlc.arg('state'),
       approver                 = sqlc.arg('approver'),
       decided_by_membership_id = sqlc.narg('decided_by_membership_id'),
       decided_by_operator_id   = sqlc.narg('decided_by_operator_id'),
       decided_at               = sqlc.narg('decided_at'),
       decision_reason          = sqlc.narg('decision_reason'),
       cancel_cause             = sqlc.narg('cancel_cause'),
       updated_at               = sqlc.arg('updated_at')
WHERE  id = sqlc.arg('id');

-- name: ListPendingEmailChangeRequestsInTenantPage :many
-- One company's queue, oldest first, keyset after (created_at, id) (idx_email_change_requests_queue).
SELECT id, tenant_id, created_by_membership_id, person_id, current_email, new_email, reason, approver, state,
       decided_by_membership_id, decided_by_operator_id, decided_at, decision_reason, cancel_cause,
       created_at, updated_at
FROM   identity.email_change_requests
WHERE  state = 'pending' AND approver = sqlc.arg('approver') AND tenant_id = sqlc.arg('tenant_id')
  AND  (created_at, id) > (sqlc.arg('after_at')::timestamptz, sqlc.arg('after_id')::uuid)
ORDER  BY created_at, id
LIMIT  sqlc.arg('row_limit');

-- name: ListPendingEmailChangeRequestsAllPage :many
-- Every company's pending requests, oldest first (idx_email_change_requests_platform_queue),
-- of one approver when sqlc.narg('approver') is set. Run under the platform scope.
SELECT id, tenant_id, created_by_membership_id, person_id, current_email, new_email, reason, approver, state,
       decided_by_membership_id, decided_by_operator_id, decided_at, decision_reason, cancel_cause,
       created_at, updated_at
FROM   identity.email_change_requests
WHERE  state = 'pending'
  AND  (sqlc.narg('approver')::text IS NULL OR approver = sqlc.narg('approver')::text)
  AND  (created_at, id) > (sqlc.arg('after_at')::timestamptz, sqlc.arg('after_id')::uuid)
ORDER  BY created_at, id
LIMIT  sqlc.arg('row_limit');

-- name: ListEmailChangeRequestsByRequesterPage :many
-- The requester's history, newest first, keyset before (created_at, id)
-- (idx_email_change_requests_requester).
SELECT id, tenant_id, created_by_membership_id, person_id, current_email, new_email, reason, approver, state,
       decided_by_membership_id, decided_by_operator_id, decided_at, decision_reason, cancel_cause,
       created_at, updated_at
FROM   identity.email_change_requests
WHERE  tenant_id = sqlc.arg('tenant_id') AND created_by_membership_id = sqlc.arg('requester')
  AND  (created_at, id) < (sqlc.arg('before_at')::timestamptz, sqlc.arg('before_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');
