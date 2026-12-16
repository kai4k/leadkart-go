-- LeadKart Go - staff two-step sign-in: TOTP factors and recovery codes (production lane Task 13,
-- spec call 8 and "Data model").
--
-- WHAT IS STORED. identity.mfa_factors holds one row per factor: the TOTP secret only sealed
-- (AES-256-GCM under the MFA keyring entry key_id names; never plain), when it was confirmed, the last
-- TOTP step a code was accepted from (a code is good once), and its revocation. A person holds at most
-- one live (unrevoked) factor (uq_mfa_factors_live_person). enrolment_challenge_id is the jti of the
-- sign-in challenge that enrolled an unconfirmed factor, so the same challenge gets the same factor
-- back. identity.mfa_recovery_codes holds each recovery code only as an HMAC under the keyring entry
-- key_id names, so a rotation that puts a new key in front keeps every issued code working while its
-- key stays configured. A code is spent (used_at) or replaced (revoked_at) once, never deleted.
--
-- identity.refresh_token_families gains mfa_at (when the session's second factor was given at sign-in)
-- and step_up_at (its last step-up), read by the step-up gates (Task 15).
--
-- RLS POSITION. A factor is a person's, not a company's: read and written only under the platform
-- scope by adapters.MfaRepositoryPG. Same position as identity.refresh_token_families.
--
-- Down drops the two tables and the two columns: every factor is lost, so staff enrol again.

-- +goose Up
-- arch-test:opt-out-rls (identity.mfa_factors is a person's second factor, not a tenant's; it is read
--   and written only under the platform scope by adapters.MfaRepositoryPG. Same position as
--   identity.refresh_token_families. See the RLS POSITION paragraph above.)
CREATE TABLE identity.mfa_factors (
    id                     uuid        PRIMARY KEY,
    person_id              uuid        NOT NULL REFERENCES identity.persons (id),
    kind                   text        NOT NULL CHECK (kind = 'totp'),
    secret_ciphertext      bytea       NOT NULL,
    key_id                 text        NOT NULL CHECK (key_id <> ''),
    enrolment_challenge_id text        NULL,
    created_at             timestamptz NOT NULL,
    confirmed_at           timestamptz NULL,
    last_used_step         bigint      NULL,
    revoked_at             timestamptz NULL,
    revoke_reason          text        NOT NULL DEFAULT '' CHECK (length(revoke_reason) <= 500),
    revoked_by_person_id   uuid        NULL,
    CONSTRAINT mfa_factors_revocation_has_reason CHECK ((revoked_at IS NULL) = (revoke_reason = ''))
);

COMMENT ON TABLE identity.mfa_factors IS 'A person''s TOTP second factor; the secret sealed (AES-256-GCM, key_id). One live factor per person; revoked, never deleted. Platform scope only.';

-- One live factor per person; also the lookup of a person's live factor.
CREATE UNIQUE INDEX uq_mfa_factors_live_person
    ON identity.mfa_factors (person_id) WHERE revoked_at IS NULL;

-- arch-test:opt-out-rls (identity.mfa_recovery_codes belongs to a factor, a person's: same position as
--   identity.mfa_factors above.)
CREATE TABLE identity.mfa_recovery_codes (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    factor_id  uuid        NOT NULL REFERENCES identity.mfa_factors (id),
    code_hmac  bytea       NOT NULL CHECK (length(code_hmac) = 32),
    key_id     text        NOT NULL CHECK (key_id <> ''),
    created_at timestamptz NOT NULL,
    used_at    timestamptz NULL,
    revoked_at timestamptz NULL,
    CONSTRAINT uq_mfa_recovery_codes_factor_hmac UNIQUE (factor_id, code_hmac)
);

COMMENT ON TABLE identity.mfa_recovery_codes IS 'A factor''s single-use recovery codes, only as HMAC-SHA256 under the MFA key key_id. Spent or replaced once, never deleted.';

-- A factor's live codes (the sign-in and the account page read them).
CREATE INDEX idx_mfa_recovery_codes_live
    ON identity.mfa_recovery_codes (factor_id) WHERE used_at IS NULL AND revoked_at IS NULL;

ALTER TABLE identity.refresh_token_families
    ADD COLUMN mfa_at     timestamptz NULL,
    ADD COLUMN step_up_at timestamptz NULL;

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON identity.mfa_factors, identity.mfa_recovery_codes TO leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE identity.refresh_token_families
    DROP COLUMN IF EXISTS step_up_at,
    DROP COLUMN IF EXISTS mfa_at;
DROP TABLE IF EXISTS identity.mfa_recovery_codes;
DROP TABLE IF EXISTS identity.mfa_factors;
