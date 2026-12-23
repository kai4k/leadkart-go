-- +goose Up
CREATE TABLE app.notes (id uuid PRIMARY KEY, is_deleted boolean NOT NULL DEFAULT false, deleted_at timestamptz);
-- +goose Down
DROP TABLE app.notes;
