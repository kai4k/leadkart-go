-- +goose Up
CREATE TABLE app.orders (
    id uuid PRIMARY KEY,
    total_amount integer NOT NULL
);
-- +goose Down
DROP TABLE app.orders;
