-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- The movement register narrowed to one type (GET /inventory/movements?type=): the company's movements of
-- that type in ledger order. The other walks use the ledger's existing (occurred_at, id) indexes.
CREATE INDEX idx_inventory_stock_movements_tenant_type
    ON inventory.stock_movements (tenant_id, type, occurred_at, id);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX inventory.idx_inventory_stock_movements_tenant_type;

-- +goose StatementEnd
