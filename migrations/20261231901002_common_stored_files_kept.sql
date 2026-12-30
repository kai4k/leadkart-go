-- A stored file is never rewritten (ADR 0098). Its own file, so the start-up repair can run it again
-- after the grants migrations (pg.PrivilegeRevokingMigrations).

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE ON common.stored_files FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
