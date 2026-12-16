-- A receipt cancel's order step is recorded once and never changed or deleted (orders.receipt_order_effects, migration
-- 20261215010012; ADR 0071, ADR 0086). The orders schema's default privileges hand the application role UPDATE and
-- DELETE on every new table, so this takes them away, and the rule is the role's as well as the RLS policies' (the table
-- has no UPDATE or DELETE policy). pg.TablePrivilegeExceptions pins the table to SELECT and INSERT; the boot check
-- refuses a role that holds more.
--
-- A migration of its own, apart from the one that creates the table, so the repair that re-runs the base grants
-- (docs/deploy/production-checklist.md, "The application role") can run this Up block after them.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON orders.receipt_order_effects FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT UPDATE, DELETE ON orders.receipt_order_effects TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
