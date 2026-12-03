-- LeadKart Go — account recovery without email (ADR 0078).
--
-- The emailed-link flows are gone: a forgotten password is reset by an admin
-- (a temporary password shown once), and a sign-in email changes by an approved
-- request or an admin's direct edit. The person row no longer carries a pending
-- reset token or a pending email change, so their columns, the pairing checks
-- and the token-hash lookup indexes go (pre-launch: no data to keep).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS identity.uq_persons_password_reset_hash;
DROP INDEX IF EXISTS identity.uq_persons_email_change_hash;

ALTER TABLE identity.persons
    DROP CONSTRAINT IF EXISTS chk_persons_password_reset_paired,
    DROP CONSTRAINT IF EXISTS chk_persons_email_change_paired,
    DROP CONSTRAINT IF EXISTS chk_persons_password_reset_failed_attempts;

ALTER TABLE identity.persons
    DROP COLUMN password_reset_token_hash,
    DROP COLUMN password_reset_expires_at,
    DROP COLUMN password_reset_failed_attempts,
    DROP COLUMN password_reset_requested_at,
    DROP COLUMN pending_email_change_new_email,
    DROP COLUMN pending_email_change_token_hash,
    DROP COLUMN pending_email_change_expires_at;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE identity.persons
    ADD COLUMN password_reset_token_hash       text        NULL,
    ADD COLUMN password_reset_expires_at       timestamptz NULL,
    ADD COLUMN password_reset_failed_attempts  integer     NOT NULL DEFAULT 0,
    ADD COLUMN password_reset_requested_at     timestamptz NULL,
    ADD COLUMN pending_email_change_new_email  text        NULL,
    ADD COLUMN pending_email_change_token_hash text        NULL,
    ADD COLUMN pending_email_change_expires_at timestamptz NULL;

ALTER TABLE identity.persons
    ADD CONSTRAINT chk_persons_password_reset_paired CHECK (
            (password_reset_token_hash IS NULL AND password_reset_expires_at IS NULL)
         OR (password_reset_token_hash IS NOT NULL AND password_reset_expires_at IS NOT NULL)
    ),
    ADD CONSTRAINT chk_persons_email_change_paired CHECK (
            (pending_email_change_new_email IS NULL
             AND pending_email_change_token_hash IS NULL
             AND pending_email_change_expires_at IS NULL)
         OR (pending_email_change_new_email IS NOT NULL
             AND pending_email_change_token_hash IS NOT NULL
             AND pending_email_change_expires_at IS NOT NULL)
    ),
    ADD CONSTRAINT chk_persons_password_reset_failed_attempts CHECK (password_reset_failed_attempts >= 0);

CREATE UNIQUE INDEX uq_persons_password_reset_hash
    ON identity.persons (password_reset_token_hash)
    WHERE password_reset_token_hash IS NOT NULL;

CREATE UNIQUE INDEX uq_persons_email_change_hash
    ON identity.persons (pending_email_change_token_hash)
    WHERE pending_email_change_token_hash IS NOT NULL;
-- +goose StatementEnd
