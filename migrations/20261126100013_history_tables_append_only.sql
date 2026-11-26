-- ADR 0076 A1, W7 and ADR 0071 (G4 fix wave): the reassignment history of tasks and of reminders is
-- kept forever. RLS has no UPDATE or DELETE policy for these tables, and the application role holds
-- SELECT and INSERT only, like crm.assignment_history's twins identity.reporting_line_history and
-- the audit tables (pg.TablePrivilegeExceptions). Nothing is rewritten; a later repair that re-runs
-- the base grants hands DELETE back, so this migration is part of that repair too.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON tasks.work_item_assignment_history FROM leadkart_app;
        REVOKE UPDATE, DELETE ON crm.reminder_assignment_history FROM leadkart_app;
        -- the reporting-line history (20261126100001) is revoked once there; repeated here because
        -- that migration creates the table and cannot be re-run by hand after a repair
        REVOKE UPDATE, DELETE ON identity.reporting_line_history FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT UPDATE, DELETE ON tasks.work_item_assignment_history TO leadkart_app;
        GRANT UPDATE, DELETE ON crm.reminder_assignment_history TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
