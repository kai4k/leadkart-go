-- AC3b item 3: a receipt and a supplier payment have exactly one author, the house pattern of every table with an operator
-- author (purchase_suppliers, products, batches, crm_leads): `operator_person_id` is LeadKart's operator person inside the
-- company's operator scope (ADR 0080) and `created_by_membership_id` the member, exactly one of the two. The session
-- membership an operator's write moves with is never stored as the author, so no reader (performance by member, exports,
-- events) credits the wrong person. The reads answer `created_by_support`. Pre-launch: every stored row is a member's, so the
-- CHECK holds and nothing is backfilled.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.receipts ADD COLUMN operator_person_id uuid NULL;
ALTER TABLE orders.receipts ALTER COLUMN created_by_membership_id DROP NOT NULL;
ALTER TABLE orders.receipts
    ADD CONSTRAINT chk_orders_receipts_one_author CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1);

ALTER TABLE purchase.supplier_payments ADD COLUMN operator_person_id uuid NULL;
ALTER TABLE purchase.supplier_payments ALTER COLUMN created_by_membership_id DROP NOT NULL;
ALTER TABLE purchase.supplier_payments
    ADD CONSTRAINT chk_purchase_supplier_payments_one_author CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1);

COMMENT ON COLUMN orders.receipts.operator_person_id IS
    'The LeadKart operator''s person who recorded the receipt inside the company''s operator scope (ADR 0080); exactly one of this and created_by_membership_id is set.';
COMMENT ON COLUMN purchase.supplier_payments.operator_person_id IS
    'The LeadKart operator''s person who recorded the payment inside the company''s operator scope (ADR 0080); exactly one of this and created_by_membership_id is set.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS. A receipt or payment is never deleted (ADR 0071) and
-- the person would be lost: such a database is recreated.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.receipts WHERE operator_person_id IS NOT NULL)
       OR EXISTS (SELECT 1 FROM purchase.supplier_payments WHERE operator_person_id IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261223010002 down: receipts or payments recorded by an operator exist; a pre-launch database is recreated, never rewritten';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.supplier_payments DROP CONSTRAINT chk_purchase_supplier_payments_one_author;
ALTER TABLE purchase.supplier_payments ALTER COLUMN created_by_membership_id SET NOT NULL;
ALTER TABLE purchase.supplier_payments DROP COLUMN operator_person_id;
ALTER TABLE orders.receipts DROP CONSTRAINT chk_orders_receipts_one_author;
ALTER TABLE orders.receipts ALTER COLUMN created_by_membership_id SET NOT NULL;
ALTER TABLE orders.receipts DROP COLUMN operator_person_id;
-- +goose StatementEnd
