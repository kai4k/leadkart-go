-- +goose Up
CREATE TABLE app.notes (id uuid PRIMARY KEY, note_code varchar(32) NOT NULL);
-- +goose Down
DROP TABLE app.notes;
