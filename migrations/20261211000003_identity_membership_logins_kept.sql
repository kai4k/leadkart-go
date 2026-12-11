-- A login is never deleted (workbook importer final review M7). identity.membership_logins says "Never
-- deleted" (20261209000001; ADR 0079 amendment 2026-12-09), but the base grants hand the application
-- role DELETE on every identity table. This takes it away, so the rule is the role's as well as the
-- code's: a leaver's login stays, switched off by its membership's state. pg.TablePrivilegeExceptions
-- pins identity.membership_logins to SELECT, INSERT and UPDATE; the boot check refuses a role that holds
-- more.
--
-- A migration of its own, apart from the one that creates the table, so the repair that re-runs the
-- base grants (docs/deploy/production-checklist.md, "The application role") can run this Up block after
-- them: the creating migration cannot be re-run.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON identity.membership_logins FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT DELETE ON identity.membership_logins TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
