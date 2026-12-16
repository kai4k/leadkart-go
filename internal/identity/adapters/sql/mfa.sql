-- name: AddMfaFactor :exec
-- MFA factors (production lane Task 13): every statement runs under the platform scope
-- (adapters.MfaRepositoryPG). The secret arrives sealed; the clock is the caller's.
INSERT INTO identity.mfa_factors
    (id, person_id, kind, secret_ciphertext, key_id, enrolment_challenge_id, created_at, confirmed_at,
     last_used_step, revoked_at, revoke_reason, revoked_by_person_id)
VALUES (sqlc.arg(id), sqlc.arg(person_id), 'totp', sqlc.arg(secret_ciphertext), sqlc.arg(key_id),
        sqlc.narg(enrolment_challenge_id), sqlc.arg(created_at), sqlc.narg(confirmed_at),
        sqlc.narg(last_used_step), sqlc.narg(revoked_at), sqlc.arg(revoke_reason), sqlc.narg(revoked_by_person_id));

-- name: GetMfaFactorForUpdate :one
-- The factor under a row lock: a code is used once and a step accepted once across replicas.
SELECT id, person_id, secret_ciphertext, key_id, enrolment_challenge_id, created_at, confirmed_at,
       last_used_step, revoked_at, revoke_reason, revoked_by_person_id
FROM   identity.mfa_factors
WHERE  id = sqlc.arg(id)
FOR UPDATE;

-- name: GetLiveMfaFactorByPerson :one
SELECT id, person_id, secret_ciphertext, key_id, enrolment_challenge_id, created_at, confirmed_at,
       last_used_step, revoked_at, revoke_reason, revoked_by_person_id
FROM   identity.mfa_factors
WHERE  person_id = sqlc.arg(person_id)
  AND  revoked_at IS NULL;

-- name: UpdateMfaFactor :execrows
UPDATE identity.mfa_factors
SET    confirmed_at = sqlc.narg(confirmed_at), last_used_step = sqlc.narg(last_used_step),
       revoked_at = sqlc.narg(revoked_at), revoke_reason = sqlc.arg(revoke_reason),
       revoked_by_person_id = sqlc.narg(revoked_by_person_id)
WHERE  id = sqlc.arg(id);

-- name: ListLiveMfaRecoveryCodes :many
SELECT key_id, code_hmac, created_at
FROM   identity.mfa_recovery_codes
WHERE  factor_id = sqlc.arg(factor_id)
  AND  used_at IS NULL
  AND  revoked_at IS NULL;

-- name: AddMfaRecoveryCode :exec
-- One code of a set (ten, issued rarely).
INSERT INTO identity.mfa_recovery_codes (factor_id, code_hmac, key_id, created_at, used_at, revoked_at)
VALUES (sqlc.arg(factor_id), sqlc.arg(code_hmac), sqlc.arg(key_id), sqlc.arg(created_at), sqlc.narg(used_at), sqlc.narg(revoked_at));

-- name: EndMfaRecoveryCode :execrows
-- A live code spent or replaced, once: a code already ended matches no row.
UPDATE identity.mfa_recovery_codes
SET    used_at = sqlc.narg(used_at), revoked_at = sqlc.narg(revoked_at)
WHERE  factor_id = sqlc.arg(factor_id)
  AND  code_hmac = sqlc.arg(code_hmac)
  AND  used_at IS NULL
  AND  revoked_at IS NULL;
