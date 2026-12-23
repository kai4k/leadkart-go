-- +goose Up
CREATE TABLE app.items (id uuid PRIMARY KEY, is_deleted boolean NOT NULL DEFAULT false);
-- +goose Down
DROP TABLE app.items;
