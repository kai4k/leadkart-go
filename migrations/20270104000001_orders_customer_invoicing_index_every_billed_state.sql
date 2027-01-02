-- Customer exposure counts an invoice whose receivable is not written yet in every billed state (PBI-91),
-- so its index must cover delivered and complete orders too.

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS orders.idx_orders_orders_customer_invoicing;
CREATE INDEX CONCURRENTLY idx_orders_orders_customer_invoicing
    ON orders.orders (tenant_id, customer_lead_id)
    WHERE state IN ('invoiced', 'dispatching', 'dispatched', 'delivered', 'complete');

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS orders.idx_orders_orders_customer_invoicing;
CREATE INDEX CONCURRENTLY idx_orders_orders_customer_invoicing
    ON orders.orders (tenant_id, customer_lead_id)
    WHERE state IN ('invoiced', 'dispatching', 'dispatched');
