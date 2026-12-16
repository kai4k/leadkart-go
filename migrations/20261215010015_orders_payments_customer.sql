-- Apply credit, customers (plan 2 Task 11 fix round, review M6): a payment names its order's customer, so a rep's Home
-- reads each customer's newest payments by an index walk under a LIMIT, never the customer's whole payment history.
--
--   * orders.payments.customer_lead_id: the customer of the payment's order. An order's customer never changes, so the
--     insert copies it from the order (InsertPayment) and nothing ever rewrites it. A developer's database that
--     already holds payments keeps migrating: each row takes its order's customer, then the column is NOT NULL.
--   * idx_orders_payments_customer_received (tenant_id, customer_lead_id, received_at DESC, id DESC): the per-customer
--     walk of HomeRecentPaymentsOfLeads, in the list's order (newest first).
--
-- The column is derived from the order and the index from the column, so the Down loses nothing.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.payments ADD COLUMN customer_lead_id uuid;
UPDATE orders.payments p
SET    customer_lead_id = o.customer_lead_id
FROM   orders.orders o
WHERE  o.tenant_id = p.tenant_id AND o.id = p.order_id;
ALTER TABLE orders.payments ALTER COLUMN customer_lead_id SET NOT NULL;

CREATE INDEX idx_orders_payments_customer_received
    ON orders.payments (tenant_id, customer_lead_id, received_at DESC, id DESC);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.idx_orders_payments_customer_received;
ALTER TABLE orders.payments DROP COLUMN customer_lead_id;
-- +goose StatementEnd
