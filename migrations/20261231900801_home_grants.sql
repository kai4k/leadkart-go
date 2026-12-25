-- LeadKart Go — privileges of the application role on the home schema (PBI-37).
--
-- Layouts are inserted and updated. DELETE is never granted (ADR 0071).
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: home grants skipped';
        RETURN;
    END IF;
    GRANT USAGE ON SCHEMA home TO leadkart_app;
    GRANT SELECT, INSERT, UPDATE ON home.member_layouts TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA home GRANT SELECT, INSERT, UPDATE ON TABLES TO leadkart_app;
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
    ALTER DEFAULT PRIVILEGES IN SCHEMA home REVOKE SELECT, INSERT, UPDATE ON TABLES FROM leadkart_app;
    REVOKE SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA home FROM leadkart_app;
    REVOKE USAGE ON SCHEMA home FROM leadkart_app;
END
$$;
-- +goose StatementEnd
