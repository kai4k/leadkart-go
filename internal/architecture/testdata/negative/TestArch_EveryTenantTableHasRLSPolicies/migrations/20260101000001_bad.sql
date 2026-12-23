-- +goose Up
CREATE TABLE orders.widgets (id uuid PRIMARY KEY);
ALTER TABLE orders.widgets ENABLE ROW LEVEL SECURITY;
-- +goose Down
DROP TABLE orders.widgets;
