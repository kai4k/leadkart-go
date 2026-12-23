-- +goose Up
CREATE TABLE app.e (
    id uuid PRIMARY KEY,
    x  uuid NOT NULL REFERENCES other.t(id)
);
-- +goose Down
DROP TABLE app.e;
