-- LeadKart Go — privileges of the application role on the purchase schema.
--
-- A new schema is not covered by 20260606000001_application_role_grants, so the module carries its
-- own grants, the shape 20261123000004_companysettings_grants documents: USAGE on the schema,
-- SELECT/INSERT/UPDATE/DELETE on its tables, USAGE and SELECT on its sequences, default privileges
-- for tables added later. The material ledger is append-only for the application (pg.
-- TablePrivilegeExceptions pins it).
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: purchase grants skipped';
        RETURN;
    END IF;
    GRANT USAGE ON SCHEMA purchase TO leadkart_app;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA purchase TO leadkart_app;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA purchase TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA purchase GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA purchase GRANT USAGE, SELECT ON SEQUENCES TO leadkart_app;
    -- the material ledger is append-only for the application
    REVOKE UPDATE, DELETE ON purchase.material_movements FROM leadkart_app;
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
    ALTER DEFAULT PRIVILEGES IN SCHEMA purchase REVOKE USAGE, SELECT ON SEQUENCES FROM leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA purchase REVOKE SELECT, INSERT, UPDATE, DELETE ON TABLES FROM leadkart_app;
    REVOKE USAGE, SELECT ON ALL SEQUENCES IN SCHEMA purchase FROM leadkart_app;
    REVOKE SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA purchase FROM leadkart_app;
    REVOKE USAGE ON SCHEMA purchase FROM leadkart_app;
END
$$;
-- +goose StatementEnd
