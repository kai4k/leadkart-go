-- A GSTIN belongs to one supplier, active or not (PBI-93): a switched-off supplier is reactivated, never
-- entered again, so its invoices cannot be booked a second time under a new id.

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS purchase.uq_purchase_suppliers_gstin;
CREATE UNIQUE INDEX CONCURRENTLY uq_purchase_suppliers_gstin
    ON purchase.suppliers (tenant_id, gstin) WHERE gstin IS NOT NULL;
DROP INDEX CONCURRENTLY IF EXISTS purchase.uq_purchase_suppliers_live_gstin;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS purchase.uq_purchase_suppliers_live_gstin;
CREATE UNIQUE INDEX CONCURRENTLY uq_purchase_suppliers_live_gstin
    ON purchase.suppliers (tenant_id, gstin) WHERE gstin IS NOT NULL AND is_active;
DROP INDEX CONCURRENTLY IF EXISTS purchase.uq_purchase_suppliers_gstin;
