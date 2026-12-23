-- +goose Up
CREATE TABLE app.notes (id uuid PRIMARY KEY, seen_at timestamptz NOT NULL);
-- +goose Down
DROP TABLE app.notes;
