-- +goose Up
CREATE TABLE app.c (
    id uuid PRIMARY KEY,
    -- y uuid REFERENCES other.commented(id),
    y  uuid REFERENCES app.d(id),
    z  uuid REFERENCES common.dead_letter(id)
);
-- +goose Down
DROP TABLE app.c;
