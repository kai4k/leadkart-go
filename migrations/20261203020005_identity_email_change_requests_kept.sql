-- identity.email_change_requests is a request and its audit trail, never deleted (ADR 0071, ADR 0078;
-- review ACR-M13), but the identity schema's default privileges handed the application role DELETE on
-- it. This takes DELETE away, so the rule is the role's as well as the code's (pg.TablePrivilegeExceptions
-- pins the table to SELECT, INSERT and UPDATE; the boot check refuses a role that holds more). It is also
-- the repair's step for the table: a repair that re-runs the base grants (docs/deploy/production-checklist.md,
-- "The application role") runs this after them.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON identity.email_change_requests FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT DELETE ON identity.email_change_requests TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
