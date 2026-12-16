-- Apply credit, customers (plan 2 Task 11 fix round, review M6): a payment names its order's customer, so a rep's Home
-- reads each customer's newest payments by an index walk under a LIMIT, never the customer's whole payment history.
--
--   * orders.payments.customer_lead_id: the customer of the payment's order. An order's customer never changes, so the
--     insert copies it from the order (InsertPayment) and nothing ever rewrites it. A developer's database that
--     already holds payments is recreated, never backfilled: the Up refuses while a payment exists and changes nothing.
--   * idx_orders_payments_customer_received (tenant_id, customer_lead_id, received_at DESC, id DESC): the per-customer
--     walk of HomeRecentPaymentsOfLeads, in the list's order (newest first).
--
-- The column is derived from the order and the index from the column, so the Down loses nothing (the Up needs an empty table).

-- +goose Up
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.payments) THEN
        RAISE EXCEPTION 'migration 20261215010015 up: payments exist; a pre-launch database is recreated (or re-imported), never backfilled';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.payments ADD COLUMN customer_lead_id uuid NOT NULL;

CREATE INDEX idx_orders_payments_customer_received
    ON orders.payments (tenant_id, customer_lead_id, received_at DESC, id DESC);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.idx_orders_payments_customer_received;
ALTER TABLE orders.payments DROP COLUMN customer_lead_id;
-- +goose StatementEnd
