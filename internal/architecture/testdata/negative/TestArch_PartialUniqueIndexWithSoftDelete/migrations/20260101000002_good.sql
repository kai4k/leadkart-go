-- +goose Up
CREATE TABLE app.notes (id uuid PRIMARY KEY, code text, is_deleted boolean NOT NULL DEFAULT false);
CREATE UNIQUE INDEX notes_code_uq ON app.notes (code) WHERE NOT is_deleted;
-- +goose Down
DROP TABLE app.notes;
