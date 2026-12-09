-- The opening balances are never deleted (ADR 0071), and an opening receivable is never rewritten
-- either: it is posted once by an import (workbook importer, Task 9; preflight H8). The orders and
-- purchase schemas' default privileges hand the application role UPDATE and DELETE on every new table,
-- so this takes them away, and the rule is the role's as well as the RLS policies' (there is no UPDATE
-- or DELETE policy on orders.opening_receivables, no DELETE policy on purchase.opening_payables).
-- pg.TablePrivilegeExceptions pins orders.opening_receivables to SELECT and INSERT and
-- purchase.opening_payables to SELECT, INSERT and UPDATE (its settlement moves); the boot check refuses
-- a role that holds more.
--
-- A migration of its own, apart from the two that create the tables, so the repair that re-runs the
-- base grants (docs/deploy/production-checklist.md, "The application role") can run this Up block
-- after them: the two creating migrations cannot be re-run.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON orders.opening_receivables FROM leadkart_app;
        REVOKE DELETE ON purchase.opening_payables FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT UPDATE, DELETE ON orders.opening_receivables TO leadkart_app;
        GRANT DELETE ON purchase.opening_payables TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
