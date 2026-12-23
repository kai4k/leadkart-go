-- +goose Up
-- ADR 0042 approves this.
ALTER TABLE app.t DROP CONSTRAINT x;
-- +goose Down
SELECT 1;
