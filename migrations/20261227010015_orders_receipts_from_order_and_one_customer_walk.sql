-- AC3b fix wave 2 (F3): the receipts' indexes carry no tag, and each statement reads the index it was designed for.
--
--   * idx_orders_receipts_customer_received (customer, received_on DESC, created_at DESC, id DESC, not cancelled) is dropped:
--     the Home's per-customer recent money reads idx_orders_receipts_customer_date instead (customer, received_on, id,
--     walked backwards; a receipt's id is a UUIDv7 minted with its created_at, so within a day id order is creation order,
--     and the cancelled receipts and order transfers are a residual of the few rows the walk passes). One index on a
--     customer's received date serves the list and the Home.
--   * idx_orders_receipts_from_order (tenant, from_order_id) is new: the transfer receipt a cancel settlement made of an
--     order is found by the order it came from (GetReturnsAfterSettlement), not by walking the customer's receipts.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.idx_orders_receipts_customer_received;
CREATE INDEX idx_orders_receipts_from_order ON orders.receipts (tenant_id, from_order_id) WHERE from_order_id IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.idx_orders_receipts_from_order;
CREATE INDEX idx_orders_receipts_customer_received
    ON orders.receipts (tenant_id, customer_lead_id, received_on DESC, created_at DESC, id DESC) WHERE cancelled_at IS NULL;
-- +goose StatementEnd
