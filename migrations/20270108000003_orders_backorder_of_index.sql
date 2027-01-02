-- An order's backorders are read with it (PBI-61).

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS orders.idx_orders_orders_backorder_of;
CREATE INDEX CONCURRENTLY idx_orders_orders_backorder_of
    ON orders.orders (tenant_id, backorder_of_order_id) WHERE backorder_of_order_id IS NOT NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS orders.idx_orders_orders_backorder_of;
