-- +goose Up
BEGIN;
CREATE TABLE app.items (id uuid PRIMARY KEY);
COMMIT;
-- +goose Down
DROP TABLE app.items;
