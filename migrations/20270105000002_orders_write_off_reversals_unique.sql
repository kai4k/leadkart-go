-- PBI-87a: a write-off is reversed once.

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_write_offs_reverses;
CREATE UNIQUE INDEX CONCURRENTLY uq_orders_write_offs_reverses
    ON orders.write_offs (tenant_id, reverses_id) WHERE reverses_id IS NOT NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_write_offs_reverses;
