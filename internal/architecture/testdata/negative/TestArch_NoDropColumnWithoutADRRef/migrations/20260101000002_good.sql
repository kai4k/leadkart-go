-- +goose Up
-- ADR 0042 approves this.
ALTER TABLE app.t DROP COLUMN x;
-- +goose Down
SELECT 1;
