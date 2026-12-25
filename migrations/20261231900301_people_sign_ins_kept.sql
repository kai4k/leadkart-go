-- LeadKart Go — the sign-in log is written once (PBI-29): the schema's default privileges grant
-- UPDATE, which it never needs.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON people.sign_ins FROM leadkart_app;
        REVOKE DELETE ON people.attendance_corrections FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
