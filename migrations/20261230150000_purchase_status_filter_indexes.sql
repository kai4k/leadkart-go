-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';
CREATE INDEX idx_purchase_grn_tenant_status_created
    ON purchase.goods_receipts (tenant_id, status, created_at DESC, id DESC);
CREATE INDEX idx_purchase_grn_tenant_supplier_status_created
    ON purchase.goods_receipts (tenant_id, supplier_id, status, created_at DESC, id DESC);
-- A bill is live or (rarely) cancelled. The cancelled ones have their own partial indexes; the live ones are
-- nearly all, so they are read in created order from the indexes that carry the status as a trailing key. A full
-- (supplier, status) index would also pull the supplier statement off its own index. The supplier one leads
-- with the supplier so that the company's read does not take it for its own.
CREATE INDEX idx_purchase_bills_tenant_status_created
    ON purchase.bills (tenant_id, status, created_at DESC, id DESC) WHERE status = 'cancelled';
CREATE INDEX idx_purchase_bills_tenant_supplier_status_created
    ON purchase.bills (supplier_id, tenant_id, status, created_at DESC, id DESC) WHERE status = 'cancelled';
DROP INDEX purchase.idx_purchase_bills_tenant_created;
CREATE INDEX idx_purchase_bills_tenant_created
    ON purchase.bills (tenant_id, created_at DESC, id DESC, status);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';
DROP INDEX purchase.idx_purchase_bills_tenant_created;
CREATE INDEX idx_purchase_bills_tenant_created
    ON purchase.bills (tenant_id, created_at DESC, id DESC);
DROP INDEX purchase.idx_purchase_grn_tenant_status_created;
DROP INDEX purchase.idx_purchase_grn_tenant_supplier_status_created;
DROP INDEX purchase.idx_purchase_bills_tenant_status_created;
DROP INDEX purchase.idx_purchase_bills_tenant_supplier_status_created;
-- +goose StatementEnd
