-- The application only reads change history (PBI-89); the triggers write it. Its own file, so the start-up
-- repair can run it again after the grants migrations (pg.PrivilegeRevokingMigrations).

-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE INSERT, UPDATE, DELETE ON common.row_history FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
