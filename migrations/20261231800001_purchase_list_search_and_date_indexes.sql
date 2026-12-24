-- Purchase list filters (PBI-16): the bill list filters by bill date, the receipt list by the day received,
-- and both search the supplier's own number by its start (validate.DocKey's form, byte order: plain btree
-- comparisons, which row-level security lets an index serve). supplier_ref_key is a stored copy of
-- supplier_ref in that form, so it can never drift from it; pre-launch, the table is small.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';
ALTER TABLE purchase.goods_receipts
    ADD COLUMN supplier_ref_key text COLLATE "C" NOT NULL
        GENERATED ALWAYS AS (upper(regexp_replace(supplier_ref, '[^a-zA-Z0-9]', '', 'g'))) STORED;
CREATE INDEX idx_purchase_grn_tenant_supplier_ref_key
    ON purchase.goods_receipts (tenant_id, supplier_ref_key);
CREATE INDEX idx_purchase_grn_tenant_received_on
    ON purchase.goods_receipts (tenant_id, received_on, id);
CREATE INDEX idx_purchase_bills_tenant_invoice_key
    ON purchase.bills (tenant_id, (invoice_key COLLATE "C"));
CREATE INDEX idx_purchase_bills_tenant_bill_date
    ON purchase.bills (tenant_id, bill_date, id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';
DROP INDEX purchase.idx_purchase_bills_tenant_bill_date;
DROP INDEX purchase.idx_purchase_bills_tenant_invoice_key;
DROP INDEX purchase.idx_purchase_grn_tenant_received_on;
DROP INDEX purchase.idx_purchase_grn_tenant_supplier_ref_key;
ALTER TABLE purchase.goods_receipts DROP COLUMN supplier_ref_key;
-- +goose StatementEnd
