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
-- The person's live factor: confirmed and unrevoked (uq_mfa_factors_live_person).
SELECT id, person_id, secret_ciphertext, key_id, enrolment_challenge_id, created_at, confirmed_at,
       last_used_step, revoked_at, revoke_reason, revoked_by_person_id
FROM   identity.mfa_factors
WHERE  person_id = sqlc.arg(person_id)
  AND  revoked_at IS NULL
  AND  confirmed_at IS NOT NULL;

-- name: GetPendingMfaFactorByPerson :one
-- The person's pending factor: unconfirmed and unrevoked (uq_mfa_factors_pending_person).
SELECT id, person_id, secret_ciphertext, key_id, enrolment_challenge_id, created_at, confirmed_at,
       last_used_step, revoked_at, revoke_reason, revoked_by_person_id
FROM   identity.mfa_factors
WHERE  person_id = sqlc.arg(person_id)
  AND  revoked_at IS NULL
  AND  confirmed_at IS NULL;

-- name: UpdateMfaFactor :execrows
UPDATE identity.mfa_factors
SET    secret_ciphertext = sqlc.arg(secret_ciphertext), key_id = sqlc.arg(key_id),
       confirmed_at = sqlc.narg(confirmed_at), last_used_step = sqlc.narg(last_used_step),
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

-- name: ListMfaFactorIDsSealedOutside :many
-- The unrevoked factors (live or pending) whose secret another key than front sealed: what
-- cmd/mfa-keys reseal moves (review sec1 I2). Rare, operator-run.
SELECT id
FROM   identity.mfa_factors
WHERE  revoked_at IS NULL
  AND  key_id <> sqlc.arg(front_key_id);

-- name: CountUnrevokedMfaFactorsByKey :many
-- How many unrevoked factors each key seals (cmd/mfa-keys status).
SELECT key_id, count(*)::bigint AS factors
FROM   identity.mfa_factors
WHERE  revoked_at IS NULL
GROUP  BY key_id;

-- name: CountLiveMfaRecoveryCodesByKey :many
-- How many live recovery codes each key's HMAC answers for (cmd/mfa-keys status).
SELECT key_id, count(*)::bigint AS codes
FROM   identity.mfa_recovery_codes
WHERE  used_at IS NULL
  AND  revoked_at IS NULL
GROUP  BY key_id;

-- name: StrikeMfaChallenge :one
-- One code attempt of a sign-in challenge, counted on its row in one atomic statement every replica
-- shares (review sec2 M-1); answers the count after it and whether the challenge was spent.
INSERT INTO identity.mfa_challenges (jti, person_id, expires_at, strikes)
VALUES (sqlc.arg(jti), sqlc.arg(person_id), sqlc.arg(expires_at), 1)
ON CONFLICT (jti) DO UPDATE SET strikes = identity.mfa_challenges.strikes + 1
RETURNING strikes, (spent_at IS NOT NULL)::boolean AS spent;

-- name: SpendMfaChallenge :execrows
-- The challenge used, once (review sec2 M-8): a challenge spent already matches no row.
UPDATE identity.mfa_challenges
SET    spent_at = sqlc.arg(spent_at)
WHERE  jti = sqlc.arg(jti)
  AND  spent_at IS NULL;

-- name: SpendMfaAttempt :execrows
-- One attempt of a person's budget of the MFA routes (RateLimit.Mfa, round 2 item 2), a GCRA on the person's
-- row in one atomic upsert every replica shares: the theoretical arrival time moves one emission interval on
-- from the later of itself and now, and only while it stays within the tolerance (the burst) of now. A spent
-- budget writes no row: the caller reads the wait with GetMfaAttemptBudget.
INSERT INTO identity.mfa_attempt_budgets AS b (person_id, tat)
VALUES (sqlc.arg(person_id), sqlc.arg(now)::timestamptz + make_interval(secs => sqlc.arg(emission_secs)::float8))
ON CONFLICT (person_id) DO UPDATE
SET    tat = GREATEST(b.tat + make_interval(secs => sqlc.arg(emission_secs)::float8), EXCLUDED.tat)
WHERE  GREATEST(b.tat + make_interval(secs => sqlc.arg(emission_secs)::float8), EXCLUDED.tat)
       <= sqlc.arg(now)::timestamptz + make_interval(secs => sqlc.arg(tolerance_secs)::float8);

-- name: GetMfaAttemptBudget :one
-- The theoretical arrival time of a person's MFA budget (the wait of a refused spend).
SELECT tat FROM identity.mfa_attempt_budgets WHERE person_id = sqlc.arg(person_id);

-- name: AddMfaOperatorCommandAudit :exec
-- The audit row of an operator command on one factor (cmd/mfa-keys moving it to the front key, review sec1
-- I2; cmd/mfa-reset), in the factor's transaction: no actor, no company; never the secret.
INSERT INTO common.audit_log_entry (id, action, occurred_at_utc, duration_ms, succeeded, payload)
VALUES (sqlc.arg(id), sqlc.arg(action), sqlc.arg(occurred_at_utc), 0, true, sqlc.arg(payload));

-- name: RegisterMfaCode :one
-- ONE atomic statement counts one code of the factor a person holds, before the code is checked (round 4).
-- Mirrors mfa.CodeCount.Register (identitytest.MfaCodeCountsContract pins it): the row is locked, then a code
-- given while a lock stands changes nothing (counted false: it must not be checked); any other adds one, and
-- the one that makes a multiple of per_lock sets the lock, the nth for lock_secs[n], the last repeating. No
-- window: only ClearMfaCodes and ResetMfaCodes take the count back to 0. The numbers are the domain's
-- (mfa.CodeLockPolicy). No row: the caller spent no attempt of the budget first, and no code is checked.
UPDATE identity.mfa_attempt_budgets b
SET    failed_codes      = CASE WHEN cur.locked THEN cur.failed_codes ELSE cur.failed_codes + 1 END,
       code_locked_until = CASE
           WHEN cur.locked THEN cur.code_locked_until
           WHEN (cur.failed_codes + 1) % sqlc.arg(per_lock)::int = 0
               THEN sqlc.arg(now)::timestamptz + make_interval(secs => (sqlc.arg(lock_secs)::float8[])[
                    LEAST((cur.failed_codes + 1) / sqlc.arg(per_lock)::int, cardinality(sqlc.arg(lock_secs)::float8[]))])
       END
FROM (
    SELECT y.person_id, y.failed_codes, y.code_locked_until,
           COALESCE(y.code_locked_until > sqlc.arg(now)::timestamptz, false) AS locked
    FROM   identity.mfa_attempt_budgets y
    WHERE  y.person_id = sqlc.arg(person_id)
    FOR    NO KEY UPDATE
) cur
WHERE  b.person_id = cur.person_id
RETURNING (NOT cur.locked)::boolean AS counted, b.failed_codes, b.code_locked_until;

-- name: GetMfaCodeCount :one
-- A person's wrong codes since the last right one and the lock on their codes; zero and NULL when the person
-- has no row yet (an aggregate over at most one row, so there is always an answer).
SELECT COALESCE(max(failed_codes), 0)::int AS failed_codes, max(code_locked_until)::timestamptz AS code_locked_until
FROM   identity.mfa_attempt_budgets
WHERE  person_id = sqlc.arg(person_id);

-- name: ClearMfaCodes :one
-- A right code's clear: the count and the lock go, unless a lock stands at now that another attempt set
-- (own_lock: the one this attempt's own registration set, NULL for every other). Mirrors
-- mfa.CodeCount.ClearableBy. failed_codes and locked_until are the count and the lock that stood.
WITH cur AS (
    SELECT y.person_id, y.failed_codes, y.code_locked_until
    FROM   identity.mfa_attempt_budgets AS y
    WHERE  y.person_id = sqlc.arg(person_id)
    FOR NO KEY UPDATE OF y
), cleared AS (
    UPDATE identity.mfa_attempt_budgets b
    SET    failed_codes = 0, code_locked_until = NULL
    FROM   cur
    WHERE  b.person_id = cur.person_id
      AND  (cur.code_locked_until IS NULL
            OR cur.code_locked_until <= sqlc.arg(now)::timestamptz
            OR cur.code_locked_until = sqlc.narg(own_lock)::timestamptz)
    RETURNING b.person_id
)
SELECT EXISTS (SELECT 1 FROM cleared) AS cleared, cur.failed_codes, cur.code_locked_until AS locked_until
FROM   cur;

-- name: ResetMfaCodes :exec
-- LeadKart staff reset the factor: the count and the lock end with it.
UPDATE identity.mfa_attempt_budgets
SET    failed_codes = 0, code_locked_until = NULL
WHERE  person_id = sqlc.arg(person_id);
