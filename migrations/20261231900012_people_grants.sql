-- LeadKart Go — privileges of the application role on the people schema (PBI-29).
--
-- No table in this schema is ever deleted from (ADR 0071), so DELETE is never granted, here or by the
-- default privileges for later tables.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: people grants skipped';
        RETURN;
    END IF;
    GRANT USAGE ON SCHEMA people TO leadkart_app;
    GRANT SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA people TO leadkart_app;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA people TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA people GRANT SELECT, INSERT, UPDATE ON TABLES TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA people GRANT USAGE, SELECT ON SEQUENCES TO leadkart_app;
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
    ALTER DEFAULT PRIVILEGES IN SCHEMA people REVOKE USAGE, SELECT ON SEQUENCES FROM leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA people REVOKE SELECT, INSERT, UPDATE ON TABLES FROM leadkart_app;
    REVOKE USAGE, SELECT ON ALL SEQUENCES IN SCHEMA people FROM leadkart_app;
    REVOKE SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA people FROM leadkart_app;
    REVOKE USAGE ON SCHEMA people FROM leadkart_app;
END
$$;
-- +goose StatementEnd
