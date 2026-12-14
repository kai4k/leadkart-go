-- The purchase lists read each page through an index keyed by the page's equality filter, then its keyset
-- order (lane PL; ADR 0038; controller ruling 2026-12-14).
--
-- Why: the list readers plan each call with its real values (plan_cache_mode = force_custom_plan, as the
-- orders lists do), so a filter whose rows span many pages is priced as many rows and walked in page order,
-- stopping at the page. That walk needs an index that starts with the company and the filter and then runs
-- in the page's order; where none existed, the planner read the filter's whole set (or the company's history)
-- and sorted it for one page, and which of the two it chose flipped with the ANALYZE sample
-- (TestPurchaseListPages_ReadTheirPageInOrder). Each index below is that walk for one filter; a partial
-- index carries the list's own literal predicate, so it is bounded by the live set (the open orders, the
-- receipts to bill, the open challans, the open payables), never by the history:
--
--   goods receipts to bill, of a supplier   (tenant, supplier, created DESC, id DESC) WHERE received, billing open
--   orders awaiting goods, of a supplier    (tenant, supplier, created DESC, id DESC) WHERE placed / part received
--   orders in a state                       (tenant, state, created DESC, id DESC)
--   orders of a supplier in a state         (tenant, supplier, state, created DESC, id DESC)
--   challans of a job worker                (tenant, job worker, created DESC, id DESC)
--   open challans, of a job worker          (tenant, [job worker,] created DESC, id DESC) WHERE open
--   payables of a supplier                  (tenant, supplier, due_on, id) WHERE outstanding, bills and openings
--   opening bills without a number          (tenant, due_on, id) WHERE outstanding AND kind = 'bill' AND number = ''
--   suppliers of a kind                     (tenant, kind, created DESC, id DESC): a rare kind (the manufacturers) is
--                                           read by its own rows, not the company's whole supplier list
--
-- The extended statistics of migration 20261214400001 are dropped, no longer needed and measured harmful:
-- they were lane ST's fix for the awaiting orders and the receipts to bill of a supplier, a plan that rested
-- on the sample; those reads now walk the supplier's own partial index, and the gate is green without them.
-- Kept, their (tenant, supplier) dependency prices one supplier's rows inside a broad supplier search's
-- per-supplier walk at 4 rows (24 without them), and the planner then reads each named supplier's rows whole
-- and sorts them (the gate red for the orders and receipts of a broad search with this migration minus the
-- drop).
--
-- Pre-launch: plain CREATE INDEX, nothing to backfill.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_purchase_grn_supplier_received_to_bill ON purchase.goods_receipts (tenant_id, supplier_id, created_at DESC, id DESC)
    WHERE status = 'received' AND billing IN ('unbilled', 'part_billed');

CREATE INDEX idx_purchase_po_supplier_awaiting ON purchase.purchase_orders (tenant_id, supplier_id, created_at DESC, id DESC)
    WHERE state IN ('placed', 'part_received');
CREATE INDEX idx_purchase_po_tenant_state_created ON purchase.purchase_orders (tenant_id, state, created_at DESC, id DESC);
CREATE INDEX idx_purchase_po_tenant_supplier_state_created ON purchase.purchase_orders (tenant_id, supplier_id, state, created_at DESC, id DESC);

CREATE INDEX idx_purchase_jw_tenant_worker_created ON purchase.jobwork_challans (tenant_id, job_worker_id, created_at DESC, id DESC);
CREATE INDEX idx_purchase_jw_open_created ON purchase.jobwork_challans (tenant_id, created_at DESC, id DESC)
    WHERE state = 'open';
CREATE INDEX idx_purchase_jw_worker_open_created ON purchase.jobwork_challans (tenant_id, job_worker_id, created_at DESC, id DESC)
    WHERE state = 'open';

CREATE INDEX idx_purchase_bills_supplier_payables ON purchase.bills (tenant_id, supplier_id, due_on, id)
    WHERE outstanding_paise > 0;
CREATE INDEX idx_purchase_opening_payables_supplier_payables ON purchase.opening_payables (tenant_id, supplier_id, due_on, id)
    WHERE outstanding_paise > 0;
CREATE INDEX idx_purchase_opening_payables_unnumbered ON purchase.opening_payables (tenant_id, due_on, id)
    WHERE outstanding_paise > 0 AND kind = 'bill' AND number = '';

CREATE INDEX idx_purchase_suppliers_tenant_kind_created ON purchase.suppliers (tenant_id, kind, created_at DESC, id DESC);

DROP STATISTICS purchase.st_goods_receipts_tenant_supplier;
DROP STATISTICS purchase.st_purchase_orders_tenant_supplier;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE STATISTICS purchase.st_purchase_orders_tenant_supplier (dependencies, mcv)
    ON tenant_id, supplier_id FROM purchase.purchase_orders;
CREATE STATISTICS purchase.st_goods_receipts_tenant_supplier (dependencies, mcv)
    ON tenant_id, supplier_id FROM purchase.goods_receipts;

DROP INDEX purchase.idx_purchase_suppliers_tenant_kind_created;
DROP INDEX purchase.idx_purchase_opening_payables_unnumbered;
DROP INDEX purchase.idx_purchase_opening_payables_supplier_payables;
DROP INDEX purchase.idx_purchase_bills_supplier_payables;
DROP INDEX purchase.idx_purchase_jw_worker_open_created;
DROP INDEX purchase.idx_purchase_jw_open_created;
DROP INDEX purchase.idx_purchase_jw_tenant_worker_created;
DROP INDEX purchase.idx_purchase_po_tenant_supplier_state_created;
DROP INDEX purchase.idx_purchase_po_tenant_state_created;
DROP INDEX purchase.idx_purchase_po_supplier_awaiting;
DROP INDEX purchase.idx_purchase_grn_supplier_received_to_bill;
-- +goose StatementEnd
