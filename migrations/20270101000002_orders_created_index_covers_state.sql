-- The Home's month count (HomeOrderStateCounts) reads one created_at range of this index. It
-- carries state so that read is index-only: without it PostgreSQL 19 prefers a skip scan of
-- idx_orders_orders_tenant_state_created, which already holds the column.

-- +goose Up
DROP INDEX orders.idx_orders_orders_tenant_created;
CREATE INDEX idx_orders_orders_tenant_created
    ON orders.orders (tenant_id, created_at DESC, id DESC) INCLUDE (state);

-- +goose Down
DROP INDEX orders.idx_orders_orders_tenant_created;
CREATE INDEX idx_orders_orders_tenant_created
    ON orders.orders (tenant_id, created_at DESC, id DESC);
