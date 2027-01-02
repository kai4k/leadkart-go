-- One reversal per movement, and one request waiting for it (PBI-87c). A count
-- is reversed by what its movements name.

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS inventory.uq_stock_movements_reverses;
CREATE UNIQUE INDEX CONCURRENTLY uq_stock_movements_reverses
    ON inventory.stock_movements (tenant_id, reverses_movement_id) WHERE reverses_movement_id IS NOT NULL;
DROP INDEX CONCURRENTLY IF EXISTS inventory.uq_stock_change_pending_reversal;
CREATE UNIQUE INDEX CONCURRENTLY uq_stock_change_pending_reversal
    ON inventory.stock_change_requests (tenant_id, reverses_movement_id) WHERE state = 'pending';
DROP INDEX CONCURRENTLY IF EXISTS inventory.idx_stock_movements_source_reference;
CREATE INDEX CONCURRENTLY idx_stock_movements_source_reference
    ON inventory.stock_movements (tenant_id, source_reference) WHERE source_reference IS NOT NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS inventory.idx_stock_movements_source_reference;
DROP INDEX CONCURRENTLY IF EXISTS inventory.uq_stock_change_pending_reversal;
DROP INDEX CONCURRENTLY IF EXISTS inventory.uq_stock_movements_reverses;
