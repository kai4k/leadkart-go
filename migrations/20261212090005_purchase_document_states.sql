-- LeadKart Go — the Purchase documents of the receipt and return sagas (design X4E §3, §4, §8, Task X4E-5).
--
-- A goods receipt and a debit note that returns goods are saved Pending, and Inventory answers by event: the
-- receipt ends received or failed, the note issued or failed (a failed document is final, with its number and
-- the reason; it is never deleted, ADR 0071).
--
--   * status       — goods_receipts: pending | received | failed; debit_notes: pending | issued | failed. No default:
--                    every writer states it.
--   * failure_*    — empty unless the document failed: the code of the closed list, and what Inventory named.
--   * failed_at    — when the document failed.
--   * requested_at — when the request was last sent to Inventory; "Try again" sends it again and restarts the
--                    five-minute stall clock (a document is stalled, derived on read, while pending past it).
--
-- Pre-launch: no backfill, so the Up refuses while either table holds a row (recreate the database, F1). The
-- Down refuses while a document is pending (its answer is still to come; roll forward instead).

-- +goose Up
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.goods_receipts) OR EXISTS (SELECT 1 FROM purchase.debit_notes) THEN
        RAISE EXCEPTION 'pre-launch: recreate the database (F1)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.goods_receipts
    ADD COLUMN status             text        NOT NULL CHECK (status IN ('pending','received','failed')),
    ADD COLUMN failure_code       varchar(100) NOT NULL DEFAULT '',
    ADD COLUMN failure_line_no    integer     NOT NULL DEFAULT 0 CHECK (failure_line_no >= 0),
    ADD COLUMN failure_field      varchar(100) NOT NULL DEFAULT '',
    ADD COLUMN failure_field_code varchar(100) NOT NULL DEFAULT '',
    ADD COLUMN failed_at          timestamptz NULL,
    ADD COLUMN requested_at       timestamptz NOT NULL,
    ADD CONSTRAINT chk_purchase_grn_failure_follows_status CHECK ((status = 'failed') = (failure_code <> '' AND failed_at IS NOT NULL));

-- A failed receipt releases the delivery it booked, so the same delivery can be posted again (design §10, call 3).
-- The guard rows are never deleted: released_at marks them, and only a live key (released_at IS NULL) is unique.
ALTER TABLE purchase.goods_receipt_keys ADD COLUMN released_at timestamptz NULL;
ALTER TABLE purchase.goods_receipt_keys DROP CONSTRAINT goods_receipt_keys_pkey;
-- The table keeps a primary key (a receipt books a line once; the domain refuses a repeated line key on one receipt),
-- which also serves the release UPDATE by receipt. The duplicate guard is the partial unique index below.
ALTER TABLE purchase.goods_receipt_keys ADD PRIMARY KEY (tenant_id, goods_receipt_id, line_key);
CREATE UNIQUE INDEX uq_purchase_grn_keys_live ON purchase.goods_receipt_keys (tenant_id, supplier_id, ref_key, line_key) WHERE released_at IS NULL;

ALTER TABLE purchase.debit_notes
    ADD COLUMN status           text        NOT NULL CHECK (status IN ('pending','issued','failed')),
    ADD COLUMN failure_code     varchar(100) NOT NULL DEFAULT '',
    ADD COLUMN failure_batch_id varchar(100) NOT NULL DEFAULT '',
    ADD COLUMN failed_at        timestamptz NULL,
    ADD COLUMN requested_at     timestamptz NOT NULL,
    ADD CONSTRAINT chk_purchase_dn_failure_follows_status CHECK ((status = 'failed') = (failure_code <> '' AND failed_at IS NOT NULL));

COMMENT ON COLUMN purchase.goods_receipts.status IS 'pending (Inventory has not answered) | received | failed; saga of design X4E §3.';
COMMENT ON COLUMN purchase.debit_notes.status IS 'pending (Inventory has not answered) | issued | failed; saga of design X4E §4.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.goods_receipt_keys WHERE released_at IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261212090005 down: a failed receipt released its keys (roll forward instead)';
    END IF;
    IF EXISTS (SELECT 1 FROM purchase.goods_receipts WHERE status = 'pending')
       OR EXISTS (SELECT 1 FROM purchase.debit_notes WHERE status = 'pending') THEN
        RAISE EXCEPTION 'migration 20261212090005 down: a goods receipt or a debit note is pending (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

DROP INDEX purchase.uq_purchase_grn_keys_live;
ALTER TABLE purchase.goods_receipt_keys DROP CONSTRAINT goods_receipt_keys_pkey;
ALTER TABLE purchase.goods_receipt_keys ADD PRIMARY KEY (tenant_id, supplier_id, ref_key, line_key), DROP COLUMN released_at;

ALTER TABLE purchase.debit_notes
    DROP CONSTRAINT chk_purchase_dn_failure_follows_status,
    DROP COLUMN requested_at, DROP COLUMN failed_at, DROP COLUMN failure_batch_id, DROP COLUMN failure_code, DROP COLUMN status;

ALTER TABLE purchase.goods_receipts
    DROP CONSTRAINT chk_purchase_grn_failure_follows_status,
    DROP COLUMN requested_at, DROP COLUMN failed_at, DROP COLUMN failure_field_code, DROP COLUMN failure_field,
    DROP COLUMN failure_line_no, DROP COLUMN failure_code, DROP COLUMN status;
-- +goose StatementEnd
