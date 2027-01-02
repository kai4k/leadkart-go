-- A cancelled bill stays in its period and is reversed in the period it was cancelled in (PBI-93), so the
-- register also walks cancelled bills by when they were cancelled.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';
CREATE INDEX idx_purchase_bills_tenant_cancelled_at
    ON purchase.bills (tenant_id, cancelled_at, id) WHERE status = 'cancelled';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';
DROP INDEX purchase.idx_purchase_bills_tenant_cancelled_at;
-- +goose StatementEnd
