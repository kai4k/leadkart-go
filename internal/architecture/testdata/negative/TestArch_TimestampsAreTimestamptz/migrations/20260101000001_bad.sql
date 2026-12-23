-- +goose Up
CREATE TABLE app.items (id uuid PRIMARY KEY, seen_at timestamp NOT NULL);
-- +goose Down
DROP TABLE app.items;
