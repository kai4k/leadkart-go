-- The backlog integration (int/backlog, 2026-11-30): every version of a sales target plan is kept,
-- never edited (pg.TablePrivilegeExceptions pins orders.target_plan_history to SELECT and INSERT).
-- 20261130020001 revokes UPDATE and DELETE once, but it creates the table and cannot be re-run by hand,
-- and a repair that re-runs the base grants (docs/deploy/production-checklist.md, "The application
-- role") hands them back. This migration is that repair's step for the table, the way
-- 20261126100013_history_tables_append_only is for the assignment histories. (purchase.material_movements
-- is revoked again by its own module grants, 20261130060002, which the repair re-runs.)
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON orders.target_plan_history FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Nothing to give back: 20261130020001 took UPDATE and DELETE away first, and its own Down drops the table.
SELECT 1;

-- +goose StatementEnd
