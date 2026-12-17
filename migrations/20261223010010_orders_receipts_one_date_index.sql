-- AC3b fix wave: one index on the receipts' received date. The receipts list (idx_orders_receipts_tenant_date, whole table,
-- ending in id) and the Home's collections and recent money (the partial idx_orders_receipts_tenant_received ending in
-- created_at) both led with (tenant_id, received_on), so a range over the dates had two candidates and the planner chose by
-- statistics. The Home reads now go through the whole-table index: the collections read a short window and drop the
-- cancelled ones and order transfers as a residual, the recent money orders its receipts by received_on, id (a receipt's id is
-- a UUIDv7 minted with its created_at, so within a day id order is creation order).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.idx_orders_receipts_tenant_received;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_orders_receipts_tenant_received ON orders.receipts (tenant_id, received_on, created_at, id) WHERE cancelled_at IS NULL;
-- +goose StatementEnd
