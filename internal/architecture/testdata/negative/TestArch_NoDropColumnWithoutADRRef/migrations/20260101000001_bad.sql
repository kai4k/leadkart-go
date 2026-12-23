-- +goose Up
ALTER TABLE app.t DROP COLUMN x;
-- +goose Down
SELECT 1;
