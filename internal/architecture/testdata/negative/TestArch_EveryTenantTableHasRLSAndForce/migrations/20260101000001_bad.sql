-- +goose Up
CREATE TABLE orders.widgets (
    id uuid PRIMARY KEY
);
-- +goose Down
DROP TABLE orders.widgets;
