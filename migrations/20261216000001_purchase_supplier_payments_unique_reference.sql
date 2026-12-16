-- A supplier payment's reference (UTR, UPI reference, cheque number) is unique within its company once it is given
-- (owner decision 2026-12-16, lane RC P1): the same money keyed twice is refused, as a customer payment's repeat is
-- (uq_orders_payments_external_reference, 409 payment_duplicate_reference). The rule is Orders' exactly: the domain
-- trims the reference, the index compares it as stored (case and inner spaces count), and an empty reference (none
-- given) repeats freely. One live payment per reference: a cancelled payment's reference does not count (controller
-- ruling 2026-12-16, reconciling "refuse repeats" with "correct a payment by cancelling it and recording it again"),
-- so a payment keyed wrong is cancelled and recorded again with the same UTR.
--
--   uq_purchase_supplier_payments_reference    (tenant_id, reference) WHERE reference <> '' AND cancelled_at IS NULL
--
-- The insert refuses a repeat (23505, mapped to payment.ErrDuplicateReference in PaymentRepository.Add); every other
-- refusal of record payment is decided before that insert, so the repeat answers last and takes no number.
--
-- Pre-launch: no backfill. The Up refuses while the data already holds a repeated reference within a company, naming
-- the fix (re-import the dev data); only live payments count.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- is_platform lets the check see every company's rows under FORCE RLS
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.supplier_payments
               WHERE reference <> '' AND cancelled_at IS NULL
               GROUP BY tenant_id, reference
               HAVING count(*) > 1) THEN
        RAISE EXCEPTION 'migration 20261216000001 up: purchase.supplier_payments holds a reference two live payments of one company share; pre-launch there is no backfill: re-import the dev data';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

CREATE UNIQUE INDEX uq_purchase_supplier_payments_reference ON purchase.supplier_payments (tenant_id, reference)
    WHERE reference <> '' AND cancelled_at IS NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX purchase.uq_purchase_supplier_payments_reference;
-- +goose StatementEnd
