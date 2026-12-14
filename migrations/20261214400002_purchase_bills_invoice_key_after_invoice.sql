-- The unique key of a supplier bill leads with the invoice, not the supplier (lane ST; ADR 0038: a keyset
-- page walks its own index to the page).
--
-- Why: the key (tenant_id, supplier_id, invoice_key, fiscal_year) shared its (tenant_id, supplier_id) prefix
-- with idx_purchase_bills_tenant_supplier_created, so a supplier's bill page (ListBillsPage by supplier,
-- SupplierStatement) had two indexes that read the same rows: the page index walks the supplier's bills
-- newest first and stops at the page; the key reads all of them and sorts. Beside a long tail of small
-- companies the planner prices one supplier at a few rows and the two cost the same, so the pick flipped
-- with each ANALYZE sample (TestPurchaseKeysetLists_UseTheirIndexUnderCustomAndGenericPlans with its tail),
-- and on the key a supplier with years of bills is read whole for each page.
--
-- The key keeps its columns and its meaning (the same supplier bill cannot be entered twice in a fiscal
-- year); only their order changes, so BillInvoiceExists, which fixes all four by equality, probes it as
-- before, and no supplier walk can use it. Pre-launch: the constraint is rebuilt in place, nothing is
-- backfilled.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.bills
    DROP CONSTRAINT bills_tenant_id_supplier_id_invoice_key_fiscal_year_key,
    ADD CONSTRAINT uq_purchase_bills_tenant_invoice_supplier UNIQUE (tenant_id, invoice_key, fiscal_year, supplier_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.bills
    DROP CONSTRAINT uq_purchase_bills_tenant_invoice_supplier,
    ADD CONSTRAINT bills_tenant_id_supplier_id_invoice_key_fiscal_year_key UNIQUE (tenant_id, supplier_id, invoice_key, fiscal_year);
-- +goose StatementEnd
