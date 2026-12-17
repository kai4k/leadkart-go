-- A receipt is cancelled, never deleted; an application of customer credit, an advance refund and an order's cancel
-- settlement are never rewritten or deleted: an undo is a reversal row (ADR 0071). The orders schema's default
-- privileges hand the application role DELETE on every new table, and UPDATE too, so this takes DELETE on
-- orders.receipts, and UPDATE and DELETE on orders.credit_applications, orders.advance_refunds and
-- orders.order_cancel_settlements, away, and the rule is the role's as well as the RLS policies' (orders.receipts has
-- no DELETE policy, the other three no UPDATE or DELETE one). pg.TablePrivilegeExceptions pins the tables to what is
-- left; the boot check refuses a role that holds more.
--
-- A migration of its own, apart from the one that creates the tables, so the repair that re-runs the base grants
-- (docs/deploy/production-checklist.md, "The application role") can run this Up block after them.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON orders.receipts FROM leadkart_app;
        REVOKE UPDATE, DELETE ON orders.credit_applications FROM leadkart_app;
        REVOKE UPDATE, DELETE ON orders.advance_refunds FROM leadkart_app;
        REVOKE UPDATE, DELETE ON orders.order_cancel_settlements FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT UPDATE, DELETE ON orders.order_cancel_settlements TO leadkart_app;
        GRANT UPDATE, DELETE ON orders.advance_refunds TO leadkart_app;
        GRANT UPDATE, DELETE ON orders.credit_applications TO leadkart_app;
        GRANT DELETE ON orders.receipts TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
