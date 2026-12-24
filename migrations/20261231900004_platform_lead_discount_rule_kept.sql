-- LeadKart Go — the lead discount rule is one row that is changed, never deleted (ADR 0071,
-- pg.TablePrivilegeExceptions pins it). The base grants give the application role DELETE on every
-- platform table, so this file takes it away again, on its own: a repair that re-runs the grants
-- re-runs it (pg.PrivilegeRevokingMigrations).
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        RAISE NOTICE 'role leadkart_app does not exist: revoke skipped';
        RETURN;
    END IF;
    REVOKE DELETE ON platform.lead_discount_rule FROM leadkart_app;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- Nothing to undo: the table's own migration drops it.
