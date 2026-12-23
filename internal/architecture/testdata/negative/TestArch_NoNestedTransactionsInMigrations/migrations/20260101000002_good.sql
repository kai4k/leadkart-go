-- +goose Up
CREATE TABLE app.notes (id uuid PRIMARY KEY);
-- +goose Down
DROP TABLE app.notes;
