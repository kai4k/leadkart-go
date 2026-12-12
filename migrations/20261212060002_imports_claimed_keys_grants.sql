-- LeadKart Go — privileges of the application role on the claimed-keys read model (conformance design
-- 2026-12-12 §4.2.3, Task IM1).
--
-- The imports schema's default privileges (20261207020003_imports_grants.sql) give every new table
-- SELECT, INSERT, UPDATE and DELETE. A claimed key is added once and never rewritten or deleted
-- (ADR 0071), so imports.claimed_keys is SELECT, INSERT (pg.TablePrivilegeExceptions pins it).
--
-- IDEMPOTENT; a NO-OP where the role does not exist. It only grants and revokes, so the production
-- repair (docs/deploy/production-checklist.md) re-runs its Up block as it is.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: imports claimed_keys grants skipped';
        RETURN;
    END IF;
    GRANT SELECT, INSERT ON imports.claimed_keys TO leadkart_app;
    REVOKE UPDATE, DELETE ON imports.claimed_keys FROM leadkart_app;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RETURN;
    END IF;
    GRANT UPDATE, DELETE ON imports.claimed_keys TO leadkart_app;
END
$$;
-- +goose StatementEnd
