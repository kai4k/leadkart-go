-- An application of credit is never rewritten or deleted (ADR 0071): an undo is a reversal row. The
-- purchase schema's default privileges hand the application role UPDATE and DELETE on every new table, so
-- this takes them away, and the rule is the role's as well as the RLS policies' (there is no UPDATE or
-- DELETE policy on purchase.credit_applications). pg.TablePrivilegeExceptions pins the table to SELECT and
-- INSERT; the boot check refuses a role that holds more.
--
-- A migration of its own, apart from the one that creates the table, so the repair that re-runs the base
-- grants (docs/deploy/production-checklist.md, "The application role") can run this Up block after them.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON purchase.credit_applications FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT UPDATE, DELETE ON purchase.credit_applications TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
