-- Extended statistics on (tenant_id, supplier_id) of the purchase orders and the goods receipts (lane ST).
--
-- Why: a SaaS table holds a long tail of small companies, each with its own suppliers, so the column
-- statistics price one company's set of suppliers at |set| / n_distinct(supplier_id) of the whole table,
-- times the company's share: a broad search (restrict_suppliers, up to query.MaxSearchSuppliers = 50 of the
-- company's suppliers, often all of them) is estimated at a sliver of the company's rows when it holds all
-- of them. On that estimate a custom plan of ListAwaitingOrdersPage reads the company's whole awaiting slice
-- through idx_purchase_po_awaiting and sorts it for one page, and ListGoodsReceiptsToBillPage reads the named
-- suppliers' whole receipt history through idx_purchase_grn_tenant_supplier_created and sorts it, instead of
-- walking their page indexes (idx_purchase_po_awaiting_created, idx_purchase_grn_to_bill) to the page.
--
-- A supplier belongs to one company, so supplier_id determines tenant_id: the functional dependency and the
-- most common (tenant, supplier) pairs let the planner price "tenant_id = $t AND supplier_id = ANY($s)" as
-- the suppliers' rows, not as their rows times the company's share. Proven by
-- TestPurchaseKeysetLists_UseTheirIndexUnderCustomAndGenericPlans beside a tail of 5,000 companies.
--
-- Statistics, not data: nothing is backfilled. They are gathered by ANALYZE; in production autovacuum's
-- ANALYZE keeps them, as it keeps the column statistics.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE STATISTICS purchase.st_purchase_orders_tenant_supplier (dependencies, mcv)
    ON tenant_id, supplier_id FROM purchase.purchase_orders;

CREATE STATISTICS purchase.st_goods_receipts_tenant_supplier (dependencies, mcv)
    ON tenant_id, supplier_id FROM purchase.goods_receipts;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP STATISTICS purchase.st_goods_receipts_tenant_supplier;
DROP STATISTICS purchase.st_purchase_orders_tenant_supplier;
-- +goose StatementEnd
