-- LeadKart Go — privileges of the application role on the documents schema (ADR 0091).
--
-- A new schema is not covered by 20260606000001_application_role_grants, so the module carries its
-- own grants, the shape 20261207020003_imports_grants documents. Nothing in the schema is ever
-- deleted (ADR 0071): uploaded files and renditions are append-only, a share link is only ever
-- updated to revoke it (pg.TablePrivilegeExceptions pins all three).
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: documents grants skipped';
        RETURN;
    END IF;
    GRANT USAGE ON SCHEMA documents TO leadkart_app;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA documents TO leadkart_app;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA documents TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA documents GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA documents GRANT USAGE, SELECT ON SEQUENCES TO leadkart_app;
    REVOKE UPDATE, DELETE ON documents.files FROM leadkart_app;
    -- 20261231901000 drops renditions; this block is also re-run by hand to repair a role's grants.
    IF to_regclass('documents.renditions') IS NOT NULL THEN
        REVOKE UPDATE, DELETE ON documents.renditions FROM leadkart_app;
    END IF;
    REVOKE DELETE ON documents.share_links FROM leadkart_app;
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
    ALTER DEFAULT PRIVILEGES IN SCHEMA documents REVOKE USAGE, SELECT ON SEQUENCES FROM leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA documents REVOKE SELECT, INSERT, UPDATE, DELETE ON TABLES FROM leadkart_app;
    REVOKE USAGE, SELECT ON ALL SEQUENCES IN SCHEMA documents FROM leadkart_app;
    REVOKE SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA documents FROM leadkart_app;
    REVOKE USAGE ON SCHEMA documents FROM leadkart_app;
END
$$;
-- +goose StatementEnd
