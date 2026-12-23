-- +goose Up
ALTER TABLE app.t DROP CONSTRAINT x;
-- +goose Down
SELECT 1;
