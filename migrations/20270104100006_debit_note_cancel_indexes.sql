-- A cancelled debit note stays on the supplier ledger at its own date and is reversed in the period it was
-- cancelled in (PBI-87b), like a cancelled bill.

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_dn_supplier_statement;
CREATE INDEX CONCURRENTLY idx_purchase_dn_supplier_statement
    ON purchase.debit_notes (tenant_id, supplier_id, created_at DESC, id DESC)
    WHERE status IN ('issued','cancelled') OR (status = 'pending' AND bill_id IS NOT NULL);
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_dn_tenant_cancelled_at;
CREATE INDEX CONCURRENTLY idx_purchase_dn_tenant_cancelled_at
    ON purchase.debit_notes (tenant_id, cancelled_at, id) WHERE status = 'cancelled';
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_dn_supplier_cancelled;
CREATE INDEX CONCURRENTLY idx_purchase_dn_supplier_cancelled
    ON purchase.debit_notes (tenant_id, supplier_id, cancelled_at DESC, id DESC) WHERE status = 'cancelled';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_dn_supplier_cancelled;
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_dn_tenant_cancelled_at;
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_dn_supplier_statement;
CREATE INDEX CONCURRENTLY idx_purchase_dn_supplier_statement
    ON purchase.debit_notes (tenant_id, supplier_id, created_at DESC, id DESC)
    WHERE status = 'issued' OR (status = 'pending' AND bill_id IS NOT NULL);
