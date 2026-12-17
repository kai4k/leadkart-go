-- AC3b part 3 (ADR 0089, list sort and filter): the receipts list. Its search is a prefix range over stored byte-order keys (a
-- receipt's number as printed, RCT-0042, and its reference lower-cased: the only form an index serves behind row-level
-- security), its derived status is a stored column (so the planner has its statistics), and each offered sort has its own index: the receipt's date (received_on) and its amount, each ending in id.
-- Pre-launch: the table is rewritten for the stored keys; nothing moves.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.receipts
    ADD COLUMN number_key    text COLLATE "C" GENERATED ALWAYS AS ('RCT-' || CASE WHEN number_seq < 1000 THEN lpad(number_seq::text, 4, '0') ELSE number_seq::text END) STORED,
    ADD COLUMN reference_key text COLLATE "C" GENERATED ALWAYS AS (lower(btrim(reference))) STORED,
    ADD COLUMN status        text GENERATED ALWAYS AS (CASE
        WHEN cancelled_at IS NOT NULL THEN 'cancelled'
        WHEN earmark = 'pending' THEN 'pending'
        WHEN earmark = 'held' THEN 'held'
        WHEN on_account_paise = 0 THEN 'applied'
        WHEN on_account_paise = amount_paise THEN 'unapplied'
        ELSE 'partly_applied' END) STORED;

CREATE INDEX idx_orders_receipts_tenant_date      ON orders.receipts (tenant_id, received_on, id);
CREATE INDEX idx_orders_receipts_tenant_amount    ON orders.receipts (tenant_id, amount_paise, id);
CREATE INDEX idx_orders_receipts_tenant_number    ON orders.receipts (tenant_id, number_key);
CREATE INDEX idx_orders_receipts_tenant_reference ON orders.receipts (tenant_id, reference_key) WHERE reference <> '';

COMMENT ON COLUMN orders.receipts.number_key IS
    'The number as printed (documentnumber.Format: RCT- and at least four digits): the receipts list''s number search is a prefix range over it.';
COMMENT ON COLUMN orders.receipts.status IS
    'The status the receipts list filters by: cancelled, pending and held (a token its order has not taken, or has), applied (nothing left on account), unapplied (all of it on account), partly_applied.';
COMMENT ON COLUMN orders.receipts.reference_key IS
    'The reference lower-cased and trimmed, in byte order: the receipts list''s reference search is a prefix range over it.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.idx_orders_receipts_tenant_reference;
DROP INDEX orders.idx_orders_receipts_tenant_number;
DROP INDEX orders.idx_orders_receipts_tenant_amount;
DROP INDEX orders.idx_orders_receipts_tenant_date;
ALTER TABLE orders.receipts DROP COLUMN status, DROP COLUMN reference_key, DROP COLUMN number_key;
-- +goose StatementEnd
