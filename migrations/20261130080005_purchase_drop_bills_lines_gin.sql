-- The GIN index over purchase.bills.lines served the receipt-to-bill read (which bills cover a goods
-- receipt) by probing every bill's lines; row-level security kept that probe off the index, and since
-- 20261130080004 the read uses the purchase.bill_receipts link table written with each bill. Nothing
-- else reads bills by their lines, so the index only costs every bill write. Dropped.

-- +goose Up
-- +goose StatementBegin

DROP INDEX IF EXISTS purchase.idx_purchase_bills_lines_gin;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

CREATE INDEX IF NOT EXISTS idx_purchase_bills_lines_gin ON purchase.bills USING gin (lines jsonb_path_ops);

-- +goose StatementEnd
