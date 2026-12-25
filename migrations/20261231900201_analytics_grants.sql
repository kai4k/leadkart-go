-- LeadKart Go — privileges of the application role on the analytics schema (PBI-32).
--
-- facts is insert-only; activity_targets is also updated. DELETE is never granted (ADR 0071).
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: analytics grants skipped';
        RETURN;
    END IF;
    GRANT USAGE ON SCHEMA analytics TO leadkart_app;
    GRANT SELECT, INSERT ON analytics.facts TO leadkart_app;
    GRANT SELECT, INSERT, UPDATE ON analytics.activity_targets TO leadkart_app;
    ALTER DEFAULT PRIVILEGES IN SCHEMA analytics GRANT SELECT, INSERT ON TABLES TO leadkart_app;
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
    ALTER DEFAULT PRIVILEGES IN SCHEMA analytics REVOKE SELECT, INSERT ON TABLES FROM leadkart_app;
    REVOKE SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA analytics FROM leadkart_app;
    REVOKE USAGE ON SCHEMA analytics FROM leadkart_app;
END
$$;
-- +goose StatementEnd
