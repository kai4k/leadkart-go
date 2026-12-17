-- A dismissal of a failed order step is written once and never changed or deleted (orders.receipt_effect_dismissals,
-- migration 20261223010005; ADR 0071). The orders schema's default privileges hand the application role UPDATE and DELETE on
-- every new table, so this takes them away; pg.TablePrivilegeExceptions pins the table to SELECT and INSERT.
--
-- A migration of its own so the repair that re-runs the base grants (docs/deploy/production-checklist.md, "The application
-- role") can run this Up block after them. IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON orders.receipt_effect_dismissals FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT UPDATE, DELETE ON orders.receipt_effect_dismissals TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
