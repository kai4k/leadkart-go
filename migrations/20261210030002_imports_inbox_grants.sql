-- LeadKart Go — privileges of the application role on the source-key ledger and the Import inbox
-- (ADR 0081).
--
-- The imports schema's default privileges (20261207020003_imports_grants.sql) give every new table
-- SELECT, INSERT, UPDATE and DELETE. Nothing here is ever deleted (ADR 0071; "rows are never deleted:
-- dismissed rows are kept with their reason"), and a claimed source key is never rewritten, so:
-- imports.source_keys is SELECT, INSERT; imports.inbox_rows is SELECT, INSERT, UPDATE
-- (pg.TablePrivilegeExceptions pins both).
--
-- IDEMPOTENT; a NO-OP where the role does not exist. The source-key ledger was dropped later
-- (20261212090001), so its lines apply only where the table still exists: the manual repair replays this file.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: imports inbox grants skipped';
        RETURN;
    END IF;
    IF to_regclass('imports.source_keys') IS NOT NULL THEN
        GRANT SELECT, INSERT ON imports.source_keys TO leadkart_app;
        REVOKE UPDATE, DELETE ON imports.source_keys FROM leadkart_app;
    END IF;
    GRANT SELECT, INSERT, UPDATE ON imports.inbox_rows TO leadkart_app;
    REVOKE DELETE ON imports.inbox_rows FROM leadkart_app;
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
    IF to_regclass('imports.source_keys') IS NOT NULL THEN
        GRANT UPDATE, DELETE ON imports.source_keys TO leadkart_app;
    END IF;
    GRANT DELETE ON imports.inbox_rows TO leadkart_app;
END
$$;
-- +goose StatementEnd
