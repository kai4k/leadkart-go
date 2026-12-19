-- LeadKart Go — the drug licence list and the document settings are never deleted (ADR 0071,
-- pg.TablePrivilegeExceptions pins both). The base grants give the application role DELETE on every
-- table of these schemas, so this file takes it away again, on its own: a repair that re-runs the
-- grants re-runs it (pg.PrivilegeRevokingMigrations).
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
    REVOKE DELETE ON identity.company_drug_licences FROM leadkart_app;
    REVOKE DELETE ON companysettings.document_settings FROM leadkart_app;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- Nothing to undo: the tables' own migrations take the same privilege away.
