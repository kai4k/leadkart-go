-- One supplier's lists walk a LIMIT 1 seek at a time (lane PL fix round 1, C-1); each seek must read only
-- the rows it keeps (lane PL fix round 1b, owner canon: a read is bounded by the page, never the history).
--
-- Why: a seek finds the next row of its index after the previous one. A condition its index neither bounds
-- (Index Cond) nor carries as its predicate is a Filter, and one seek then reads past every row of the
-- supplier the condition drops, however many: the read is bounded by the supplier's history, not the page
-- (TestPurchaseListPages_ReadTheirPageInOrder, red on a Filter in a seek). Three seeks filtered so; each
-- index below carries the statement's literal condition as its predicate, so every row a seek reads is one
-- the page keeps:
--
--   a supplier's opening bills without a number   (tenant, supplier, due_on, id)
--     (?missing=bill_number)                        WHERE outstanding AND kind = 'bill' AND number = ''
--     idx_purchase_opening_payables_unnumbered (migration 20261214500001) cannot serve it: its key
--     (tenant, due_on, id) does not lead with the supplier. It stays for the company's page.
--   a supplier's receipts to bill                 (tenant, supplier, created DESC, id DESC)
--                                                   WHERE status = 'received' AND billing open
--     replaces idx_purchase_grn_supplier_to_bill (migration 20261214500001), whose predicate left out the
--     status: a pending or failed receipt stays unbilled, and the seek read past each of them.
--   a supplier's statement debit notes            (tenant, supplier, created DESC, id DESC)
--                                                   WHERE issued, or pending against a bill
--     the debit note list itself (every status) keeps idx_purchase_dn_tenant_supplier_created.
--
-- Pre-launch: plain CREATE INDEX, nothing to backfill.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_purchase_opening_payables_supplier_unnumbered ON purchase.opening_payables (tenant_id, supplier_id, due_on, id)
    WHERE outstanding_paise > 0 AND kind = 'bill' AND number = '';

CREATE INDEX idx_purchase_grn_supplier_received_to_bill ON purchase.goods_receipts (tenant_id, supplier_id, created_at DESC, id DESC)
    WHERE status = 'received' AND billing IN ('unbilled', 'part_billed');
DROP INDEX purchase.idx_purchase_grn_supplier_to_bill;

CREATE INDEX idx_purchase_dn_supplier_statement ON purchase.debit_notes (tenant_id, supplier_id, created_at DESC, id DESC)
    WHERE status = 'issued' OR (status = 'pending' AND bill_id IS NOT NULL);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX purchase.idx_purchase_dn_supplier_statement;
CREATE INDEX idx_purchase_grn_supplier_to_bill ON purchase.goods_receipts (tenant_id, supplier_id, created_at DESC, id DESC)
    WHERE billing IN ('unbilled', 'part_billed');
DROP INDEX purchase.idx_purchase_grn_supplier_received_to_bill;
DROP INDEX purchase.idx_purchase_opening_payables_supplier_unnumbered;
-- +goose StatementEnd
