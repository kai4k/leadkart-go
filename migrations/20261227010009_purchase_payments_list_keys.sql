-- AC3b part 3 (ADR 0089, list sort and filter): the supplier payments list. Its search is a prefix range over stored byte-order
-- keys (a payment's number as printed, PAY-0042, and its reference lower-cased: the only form an index serves behind row-level
-- security), its derived status is a stored column (so the planner has its statistics), and each offered sort has its own index:
-- the payment's date (paid_on) and its amount, each ending in id. Pre-launch: the table is rewritten for the stored keys.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.supplier_payments
    ADD COLUMN number_key    text COLLATE "C" GENERATED ALWAYS AS ('PAY-' || CASE WHEN number_seq < 1000 THEN lpad(number_seq::text, 4, '0') ELSE number_seq::text END) STORED,
    ADD COLUMN reference_key text COLLATE "C" GENERATED ALWAYS AS (lower(btrim(reference))) STORED,
    ADD COLUMN status        text GENERATED ALWAYS AS (CASE
        WHEN cancelled_at IS NOT NULL THEN 'cancelled'
        WHEN on_account_paise = 0 THEN 'applied'
        WHEN on_account_paise = amount_paise THEN 'unapplied'
        ELSE 'partly_applied' END) STORED;

CREATE INDEX idx_purchase_payments_tenant_paid_on   ON purchase.supplier_payments (tenant_id, paid_on, id);
CREATE INDEX idx_purchase_payments_tenant_amount    ON purchase.supplier_payments (tenant_id, amount_paise, id);
CREATE INDEX idx_purchase_payments_tenant_number    ON purchase.supplier_payments (tenant_id, number_key);
CREATE INDEX idx_purchase_payments_tenant_reference ON purchase.supplier_payments (tenant_id, reference_key) WHERE reference <> '';
-- cancelled payments are rare (a few in a hundred): their own partial index bounds "the cancelled ones" by them (sorted by the sort asked
-- for), where a status filter on a sort index would read the company's history to find them.
CREATE INDEX idx_purchase_payments_cancelled ON purchase.supplier_payments (tenant_id, paid_on, id) WHERE status = 'cancelled';

COMMENT ON COLUMN purchase.supplier_payments.number_key IS
    'The number as printed (docnumber.Format: PAY- and at least four digits): the payments list''s number search is a prefix range over it.';
COMMENT ON COLUMN purchase.supplier_payments.reference_key IS
    'The reference lower-cased and trimmed, in byte order: the payments list''s reference search is a prefix range over it.';
COMMENT ON COLUMN purchase.supplier_payments.status IS
    'The status the payments list filters by: cancelled, applied (nothing left on account), unapplied (all of it on account), partly_applied.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX purchase.idx_purchase_payments_cancelled;
DROP INDEX purchase.idx_purchase_payments_tenant_reference;
DROP INDEX purchase.idx_purchase_payments_tenant_number;
DROP INDEX purchase.idx_purchase_payments_tenant_amount;
DROP INDEX purchase.idx_purchase_payments_tenant_paid_on;
ALTER TABLE purchase.supplier_payments DROP COLUMN status, DROP COLUMN reference_key, DROP COLUMN number_key;
-- +goose StatementEnd
