-- +goose Up
DROP TABLE app.t;
-- +goose Down
SELECT 1;
