-- +goose Up
CREATE TABLE orders.gadgets (
    id uuid PRIMARY KEY
);
ALTER TABLE orders.gadgets ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.gadgets FORCE ROW LEVEL SECURITY;
-- +goose Down
DROP TABLE orders.gadgets;
