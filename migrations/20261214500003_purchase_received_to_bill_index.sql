-- The company's receipts to bill walk an index that holds only them (lane PL fix round 1c, controller
-- ruling 2026-12-14; owner canon: a read is bounded by the page, never the history).
--
-- Why: ListGoodsReceiptsToBillPage (and ReceiptsToBillCount) keep status = 'received' AND billing IN
-- ('unbilled', 'part_billed'). idx_purchase_grn_to_bill (migration 20261130060001) carries only the billing
-- predicate, so the walk checked the status as a Filter and read past every pending or failed receipt left
-- unbilled; those stay unbilled for good, so the read grew with the receipt history, not the page
-- (TestPurchaseListPages_ReadTheirPageInOrder, red on a Filter in a walk). The index below carries the list's
-- whole condition as its predicate, so every row the walk reads is one the page keeps; it replaces
-- idx_purchase_grn_to_bill, which nothing else reads. A supplier's receipts to bill walk
-- idx_purchase_grn_supplier_received_to_bill (migration 20261214500002), the same predicate.
--
-- Pre-launch: plain CREATE INDEX, nothing to backfill.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_purchase_grn_received_to_bill ON purchase.goods_receipts (tenant_id, created_at DESC, id DESC)
    WHERE status = 'received' AND billing IN ('unbilled', 'part_billed');
DROP INDEX purchase.idx_purchase_grn_to_bill;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_purchase_grn_to_bill ON purchase.goods_receipts (tenant_id, created_at DESC, id DESC)
    WHERE billing IN ('unbilled', 'part_billed');
DROP INDEX purchase.idx_purchase_grn_received_to_bill;
-- +goose StatementEnd
