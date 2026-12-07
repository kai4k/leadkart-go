-- LeadKart Go — bulk import of members (plan 2026-12-07, Plan 2 Task 2).
--
-- 1. identity.persons.password_hash becomes nullable: a person added by a bulk import has
--    no credential until activation issues a temporary password (ADR 0079, pre-flight F7).
--    Sign-in refuses a person without one exactly like a wrong password.
-- 2. identity.tenant_memberships.import_id names the import that created a membership
--    (NULL for every member added any other way), so the members list can show one import's
--    people (?import_id=). The partial index serves that filter within a tenant.
--
-- Pre-launch: no backfill. Metadata-only ALTERs (no table rewrite); the index is built on a
-- column that is NULL on every existing row, so it starts empty.
--
-- Down: password_hash SET NOT NULL fails while any person without a credential exists
-- (an imported person not yet activated); that is deliberate, the rollback must not
-- invent a credential. Activate or remove such test rows first (pre-launch only).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.persons
    ALTER COLUMN password_hash DROP NOT NULL;

COMMENT ON COLUMN identity.persons.password_hash IS
    'Argon2id PHC string. NULL = no credential yet: a person added by a bulk import, until activation issues a temporary password.';

ALTER TABLE identity.tenant_memberships
    ADD COLUMN import_id uuid NULL;

COMMENT ON COLUMN identity.tenant_memberships.import_id IS
    'The bulk import that created this membership; NULL for a member added any other way.';

CREATE INDEX idx_memberships_tenant_import
    ON identity.tenant_memberships (tenant_id, import_id)
    WHERE import_id IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX identity.idx_memberships_tenant_import;

ALTER TABLE identity.tenant_memberships
    DROP COLUMN import_id;

COMMENT ON COLUMN identity.persons.password_hash IS NULL;

ALTER TABLE identity.persons
    ALTER COLUMN password_hash SET NOT NULL;
-- +goose StatementEnd
