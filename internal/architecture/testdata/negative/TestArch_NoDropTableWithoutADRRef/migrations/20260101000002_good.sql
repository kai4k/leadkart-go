-- +goose Up
-- ADR 0042
DROP TABLE app.t;
-- +goose Down
SELECT 1;
