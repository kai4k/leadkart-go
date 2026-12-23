-- +goose Up
CREATE TABLE orders.gadgets (id uuid PRIMARY KEY);
ALTER TABLE orders.gadgets ENABLE ROW LEVEL SECURITY;
CREATE POLICY p ON orders.gadgets USING (true);
-- +goose Down
DROP TABLE orders.gadgets;
