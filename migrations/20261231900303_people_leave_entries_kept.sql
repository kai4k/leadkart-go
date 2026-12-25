-- LeadKart Go — leave balance entries are written once (PBI-30): the schema's default privileges grant
-- UPDATE, which they never need.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON people.leave_entries FROM leadkart_app;
        REVOKE DELETE ON people.leave_types, people.leave_accounts, people.leave_requests FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
