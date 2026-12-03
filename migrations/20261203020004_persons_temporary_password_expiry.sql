-- LeadKart Go — the lifetime of an admin-issued temporary password (ADR 0078,
-- review ACR-C2).
--
-- An admin's password reset hands out a temporary password; it signs in only
-- until temporary_password_expires_at (config identity.temporary_password_ttl,
-- 24h by default), and is ended at once when the member leaves the company or
-- the person joins another one. NULL: the password is the person's own. A
-- temporary password is always one the person must change, so an expiry never
-- stands without must_change_password.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.persons
    ADD COLUMN temporary_password_expires_at timestamptz NULL;

ALTER TABLE identity.persons
    ADD CONSTRAINT chk_persons_temporary_password_must_change
        CHECK (temporary_password_expires_at IS NULL OR must_change_password);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE identity.persons
    DROP CONSTRAINT IF EXISTS chk_persons_temporary_password_must_change;

ALTER TABLE identity.persons
    DROP COLUMN IF EXISTS temporary_password_expires_at;
-- +goose StatementEnd
