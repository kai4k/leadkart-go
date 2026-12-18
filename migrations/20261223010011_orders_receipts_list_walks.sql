-- AC3b fix wave (ADR 0089 sections 6 and 7): the receipts list reads a customer's receipts, an order's receipts and the rare
-- statuses in the order of the sort it was asked for, never by sorting what an index returned. A customer's page walks
-- (tenant, customer, sort key, id) under its own LIMIT (a rep's scope: one such walk per customer, merged), an order's walks
-- (tenant, order, sort key, id), and cancelled, pending and held receipts (a few in a hundred) have their own partial index in
-- each sort's order, so a status filter reads them alone and not the company's history. The index the order read had by
-- created_at is replaced by the two by the sort keys.
--
-- The customer and order indexes are partial on `status IS NOT NULL` (always true: the stored status is never NULL) as a tag: only the
-- list's walks say it (their seeks carry it), so no other statement that probes a customer's or an order's receipts can be planned onto
-- them in place of the index it was designed and gated for (idx_orders_receipts_customer_created, _order_earmarked, _customer_received).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_orders_receipts_customer_date   ON orders.receipts (tenant_id, customer_lead_id, received_on, id) WHERE status IS NOT NULL;
CREATE INDEX idx_orders_receipts_customer_amount ON orders.receipts (tenant_id, customer_lead_id, amount_paise, id) WHERE status IS NOT NULL;
CREATE INDEX idx_orders_receipts_order_date      ON orders.receipts (tenant_id, order_id, received_on, id) WHERE order_id IS NOT NULL AND status IS NOT NULL;
CREATE INDEX idx_orders_receipts_order_amount    ON orders.receipts (tenant_id, order_id, amount_paise, id) WHERE order_id IS NOT NULL AND status IS NOT NULL;
CREATE INDEX idx_orders_receipts_rare_date       ON orders.receipts (tenant_id, received_on, id) WHERE status IN ('cancelled', 'pending', 'held');
CREATE INDEX idx_orders_receipts_rare_amount     ON orders.receipts (tenant_id, amount_paise, id) WHERE status IN ('cancelled', 'pending', 'held');
DROP INDEX orders.idx_orders_receipts_order;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_orders_receipts_order ON orders.receipts (tenant_id, order_id, created_at DESC, id DESC) WHERE order_id IS NOT NULL;
DROP INDEX orders.idx_orders_receipts_rare_amount;
DROP INDEX orders.idx_orders_receipts_rare_date;
DROP INDEX orders.idx_orders_receipts_order_amount;
DROP INDEX orders.idx_orders_receipts_order_date;
DROP INDEX orders.idx_orders_receipts_customer_amount;
DROP INDEX orders.idx_orders_receipts_customer_date;
-- +goose StatementEnd
