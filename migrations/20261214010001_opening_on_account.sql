-- On-account receipts and payments in the opening balances (workbook importer, lane OA; owner 2026-12-14).
--
-- A MARG company's pending list holds, besides its open bills, the receipts and payments that were never
-- set against a bill (MARG writes them as bill `*`, invoice type O). They are not bills: they land as a
-- third kind, `on_account`, in orders.opening_receivables (a customer's receipt) and in
-- purchase.opening_payables (a payment to a supplier). An on-account entry is a credit on the party's
-- account: its open amount is below zero, it has no due date (due on its own date), no terms and no bill
-- amount, and its number (the voucher's) is optional. It counts in the party's balance as a negative
-- opening bill does and, like one, is never listed, aged or reminded of; no payment is ever allocated to
-- it (the application refuses one; on a payable the paid CHECK already holds settlement to open_paise > 0).
--
-- Posted once: an on-account entry with a number is one per (company, party, number, date), as a bill is
-- (the importer reads these indexes first and answers a repeat as clashing; a clash met on the write is
-- the import's 409). One without a number has no natural key: only its source key protects it.
--
-- Pre-launch: nothing to backfill. The Down refuses while an on-account entry exists (a rollback never
-- destroys business records: roll forward instead).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.opening_receivables DROP CONSTRAINT opening_receivables_kind_check;
ALTER TABLE orders.opening_receivables ADD CONSTRAINT opening_receivables_kind_check
    CHECK (kind IN ('bill', 'difference', 'on_account'));
ALTER TABLE orders.opening_receivables DROP CONSTRAINT orders_opening_receivables_bill_number_check;
ALTER TABLE orders.opening_receivables ADD CONSTRAINT orders_opening_receivables_bill_number_check
    CHECK (kind <> 'bill' OR number <> '');
ALTER TABLE orders.opening_receivables ADD CONSTRAINT orders_opening_receivables_on_account_check
    CHECK (kind <> 'on_account'
           OR (open_paise < 0 AND due_on = bill_date AND terms_days = 0 AND bill_amount_paise IS NULL));
CREATE UNIQUE INDEX uq_orders_opening_receivables_on_account
    ON orders.opening_receivables (tenant_id, customer_lead_id, number, bill_date)
    WHERE kind = 'on_account' AND number <> '';

ALTER TABLE purchase.opening_payables DROP CONSTRAINT opening_payables_kind_check;
ALTER TABLE purchase.opening_payables ADD CONSTRAINT opening_payables_kind_check
    CHECK (kind IN ('bill', 'difference', 'on_account'));
ALTER TABLE purchase.opening_payables DROP CONSTRAINT purchase_opening_payables_bill_number_check;
ALTER TABLE purchase.opening_payables ADD CONSTRAINT purchase_opening_payables_bill_number_check
    CHECK (kind <> 'bill' OR number <> '');
ALTER TABLE purchase.opening_payables ADD CONSTRAINT purchase_opening_payables_on_account_check
    CHECK (kind <> 'on_account'
           OR (open_paise < 0 AND due_on = bill_date AND terms_days = 0 AND bill_amount_paise IS NULL));
CREATE UNIQUE INDEX uq_purchase_opening_payables_on_account
    ON purchase.opening_payables (tenant_id, supplier_id, number, bill_date)
    WHERE kind = 'on_account' AND number <> '';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.opening_receivables WHERE kind = 'on_account')
       OR EXISTS (SELECT 1 FROM purchase.opening_payables WHERE kind = 'on_account') THEN
        RAISE EXCEPTION 'migration 20261214010001 down: on-account opening entries exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS purchase.uq_purchase_opening_payables_on_account;
ALTER TABLE purchase.opening_payables DROP CONSTRAINT purchase_opening_payables_on_account_check;
ALTER TABLE purchase.opening_payables DROP CONSTRAINT purchase_opening_payables_bill_number_check;
ALTER TABLE purchase.opening_payables ADD CONSTRAINT purchase_opening_payables_bill_number_check
    CHECK (kind = 'difference' OR number <> '');
ALTER TABLE purchase.opening_payables DROP CONSTRAINT opening_payables_kind_check;
ALTER TABLE purchase.opening_payables ADD CONSTRAINT opening_payables_kind_check
    CHECK (kind IN ('bill', 'difference'));

DROP INDEX IF EXISTS orders.uq_orders_opening_receivables_on_account;
ALTER TABLE orders.opening_receivables DROP CONSTRAINT orders_opening_receivables_on_account_check;
ALTER TABLE orders.opening_receivables DROP CONSTRAINT orders_opening_receivables_bill_number_check;
ALTER TABLE orders.opening_receivables ADD CONSTRAINT orders_opening_receivables_bill_number_check
    CHECK (kind = 'difference' OR number <> '');
ALTER TABLE orders.opening_receivables DROP CONSTRAINT opening_receivables_kind_check;
ALTER TABLE orders.opening_receivables ADD CONSTRAINT opening_receivables_kind_check
    CHECK (kind IN ('bill', 'difference'));
-- +goose StatementEnd
