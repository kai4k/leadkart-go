-- +goose Up
DO $$ BEGIN PERFORM 1; END $$;
-- +goose Down
SELECT 1;
