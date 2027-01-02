-- The purchase register and the ITC summary read the debit notes of a period by their date (PBI-87b).

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_dn_tenant_note_date;
CREATE INDEX CONCURRENTLY idx_purchase_dn_tenant_note_date
    ON purchase.debit_notes (tenant_id, note_date, id) WHERE status IN ('issued', 'cancelled');
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_dn_tenant_supplier_note_date;
CREATE INDEX CONCURRENTLY idx_purchase_dn_tenant_supplier_note_date
    ON purchase.debit_notes (tenant_id, supplier_id, note_date, id) WHERE status IN ('issued', 'cancelled');

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_dn_tenant_supplier_note_date;
DROP INDEX CONCURRENTLY IF EXISTS purchase.idx_purchase_dn_tenant_note_date;
