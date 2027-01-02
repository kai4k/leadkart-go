-- A quotation still converts once; its backorders are further orders of it (PBI-61).

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_quotation_first_order;
CREATE UNIQUE INDEX CONCURRENTLY uq_orders_quotation_first_order
    ON orders.orders (tenant_id, approved_quotation_id) WHERE backorder_of_order_id IS NULL;
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_approved_quotation;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_approved_quotation;
CREATE UNIQUE INDEX CONCURRENTLY uq_orders_approved_quotation
    ON orders.orders (tenant_id, approved_quotation_id);
DROP INDEX CONCURRENTLY IF EXISTS orders.uq_orders_quotation_first_order;
