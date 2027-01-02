-- A cancelled bill stays in its period and is reversed in the period it was cancelled in (PBI-93), so the
-- register and the supplier ledger also walk cancelled documents by when they were cancelled. The ledger now
-- lists cancelled payments too, so the full (tenant, supplier, created_at) index serves it and the partial one goes.

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_bills_tenant_cancelled_at;
CREATE INDEX CONCURRENTLY idx_purchase_bills_tenant_cancelled_at
    ON purchase.bills (tenant_id, cancelled_at, id) WHERE status = 'cancelled';
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_bills_supplier_cancelled;
CREATE INDEX CONCURRENTLY idx_purchase_bills_supplier_cancelled
    ON purchase.bills (tenant_id, supplier_id, cancelled_at DESC, id DESC) WHERE status = 'cancelled';
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_payments_supplier_cancelled;
CREATE INDEX CONCURRENTLY idx_purchase_payments_supplier_cancelled
    ON purchase.supplier_payments (tenant_id, supplier_id, cancelled_at DESC, id DESC) WHERE cancelled_at IS NOT NULL;
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_payments_supplier_statement;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_payments_supplier_statement;
CREATE INDEX CONCURRENTLY idx_purchase_payments_supplier_statement
    ON purchase.supplier_payments (tenant_id, supplier_id, created_at DESC, id DESC) WHERE cancelled_at IS NULL;
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_payments_supplier_cancelled;
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_bills_supplier_cancelled;
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_bills_tenant_cancelled_at;
