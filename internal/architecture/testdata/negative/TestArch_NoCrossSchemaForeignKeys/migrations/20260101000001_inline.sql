-- +goose Up
CREATE TABLE app.a (
    id uuid PRIMARY KEY,
    x  uuid NOT NULL REFERENCES other.t(id)
);
-- +goose Down
DROP TABLE app.a;
