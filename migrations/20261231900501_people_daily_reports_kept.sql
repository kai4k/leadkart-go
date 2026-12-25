-- LeadKart Go — reports and reviews are never deleted and the reminder mark is written once
-- (PBI-31): the schema's default privileges grant more than these tables need.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON people.daily_reports, people.performance_reviews FROM leadkart_app;
        REVOKE UPDATE, DELETE ON people.report_due_sent FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
