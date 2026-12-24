-- LeadKart Go — privileges of the application role on the exports schema (ADR 0094), the shape of
-- 20261230010002_documents_grants. IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: exports grants skipped';
        RETURN;
    END IF;
    GRANT USAGE ON SCHEMA exports TO leadkart_app;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA exports TO leadkart_app;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA exports TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA exports GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA exports GRANT USAGE, SELECT ON SEQUENCES TO leadkart_app;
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
    ALTER DEFAULT PRIVILEGES IN SCHEMA exports REVOKE USAGE, SELECT ON SEQUENCES FROM leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA exports REVOKE SELECT, INSERT, UPDATE, DELETE ON TABLES FROM leadkart_app;
    REVOKE USAGE, SELECT ON ALL SEQUENCES IN SCHEMA exports FROM leadkart_app;
    REVOKE SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA exports FROM leadkart_app;
    REVOKE USAGE ON SCHEMA exports FROM leadkart_app;
END
$$;
-- +goose StatementEnd
