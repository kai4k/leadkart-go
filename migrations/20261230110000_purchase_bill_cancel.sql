-- LeadKart Go — cancelling a purchase bill (plan W1 Task 4).
--
--   * bills.status    — live | cancelled, with who, when and why. Only a bill nothing has settled is
--                       cancelled; it then owes nothing. Nothing is deleted (ADR 0071): it keeps its number
--                       and lines.
--   * invoice key     — unique among live bills only, so the supplier's invoice can be entered again.
--   * supplier walk  — idx_purchase_bills_tenant_supplier_created carries status as its last key, so the
--                       statement skips cancelled bills inside the index instead of reading them.
--   * released_bill_ids — the cancelled bills a receipt has taken its billed quantities back from: the
--                       replay guard of the release, which happens by event, one receipt at a time.
--
-- The Down refuses while a bill is cancelled (roll forward).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.bills
    ADD COLUMN status                     text         NOT NULL DEFAULT 'live' CHECK (status IN ('live','cancelled')),
    ADD COLUMN cancel_reason              text         NOT NULL DEFAULT '' CHECK (char_length(cancel_reason) <= 500),
    ADD COLUMN cancelled_at               timestamptz  NULL,
    ADD COLUMN cancelled_by_membership_id uuid         NULL,
    ADD CONSTRAINT chk_purchase_bills_cancelled_at_follows_status CHECK ((status = 'cancelled') = (cancelled_at IS NOT NULL)),
    ADD CONSTRAINT chk_purchase_bills_cancelled_owes_nothing CHECK (status <> 'cancelled' OR outstanding_paise = 0),
    DROP CONSTRAINT uq_purchase_bills_tenant_invoice_supplier,
    -- a live bill splits its total between paid, debited and outstanding; a cancelled one holds nothing
    DROP CONSTRAINT bills_check,
    ADD CONSTRAINT bills_check CHECK (paid_paise + debited_paise + outstanding_paise = CASE status WHEN 'cancelled' THEN 0 ELSE total_paise END);

CREATE UNIQUE INDEX uq_purchase_bills_live_invoice
    ON purchase.bills (tenant_id, invoice_key, fiscal_year, supplier_id) WHERE status = 'live';

-- same name and leading keys: the list by supplier reads it as before
DROP INDEX purchase.idx_purchase_bills_tenant_supplier_created;
CREATE INDEX idx_purchase_bills_tenant_supplier_created
    ON purchase.bills (tenant_id, supplier_id, created_at DESC, id DESC, status);

ALTER TABLE purchase.goods_receipts
    ADD COLUMN released_bill_ids uuid[] NOT NULL DEFAULT '{}';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.bills WHERE status = 'cancelled') THEN
        RAISE EXCEPTION 'migration 20261230110000 down: a purchase bill was cancelled (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.goods_receipts DROP COLUMN released_bill_ids;

DROP INDEX purchase.uq_purchase_bills_live_invoice;
DROP INDEX purchase.idx_purchase_bills_tenant_supplier_created;
CREATE INDEX idx_purchase_bills_tenant_supplier_created
    ON purchase.bills (tenant_id, supplier_id, created_at DESC, id DESC);

ALTER TABLE purchase.bills
    DROP CONSTRAINT bills_check,
    ADD CONSTRAINT bills_check CHECK (paid_paise + debited_paise + outstanding_paise = total_paise),
    DROP CONSTRAINT chk_purchase_bills_cancelled_owes_nothing,
    DROP CONSTRAINT chk_purchase_bills_cancelled_at_follows_status,
    DROP COLUMN cancelled_by_membership_id, DROP COLUMN cancelled_at, DROP COLUMN cancel_reason, DROP COLUMN status,
    ADD CONSTRAINT uq_purchase_bills_tenant_invoice_supplier UNIQUE (tenant_id, invoice_key, fiscal_year, supplier_id);
-- +goose StatementEnd
