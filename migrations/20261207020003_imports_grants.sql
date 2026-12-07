-- LeadKart Go — privileges of the application role on the imports schema (ADR 0080).
--
-- A new schema is not covered by 20260606000001_application_role_grants, so the module carries its
-- own grants, the shape 20261130060002_purchase_grants documents: USAGE on the schema, DML on its
-- tables, USAGE and SELECT on its sequences, default privileges for tables added later. Nothing in
-- the schema is ever deleted (ADR 0071): the import log is inserted and updated, never deleted; the
-- chunk ledger is append-only (pg.TablePrivilegeExceptions pins both).
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: imports grants skipped';
        RETURN;
    END IF;
    GRANT USAGE ON SCHEMA imports TO leadkart_app;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA imports TO leadkart_app;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA imports TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA imports GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA imports GRANT USAGE, SELECT ON SEQUENCES TO leadkart_app;
    -- the log is never deleted; the ledger is append-only
    REVOKE DELETE ON imports.import_log FROM leadkart_app;
    REVOKE UPDATE, DELETE ON imports.import_chunks FROM leadkart_app;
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
    ALTER DEFAULT PRIVILEGES IN SCHEMA imports REVOKE USAGE, SELECT ON SEQUENCES FROM leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA imports REVOKE SELECT, INSERT, UPDATE, DELETE ON TABLES FROM leadkart_app;
    REVOKE USAGE, SELECT ON ALL SEQUENCES IN SCHEMA imports FROM leadkart_app;
    REVOKE SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA imports FROM leadkart_app;
    REVOKE USAGE ON SCHEMA imports FROM leadkart_app;
END
$$;
-- +goose StatementEnd
