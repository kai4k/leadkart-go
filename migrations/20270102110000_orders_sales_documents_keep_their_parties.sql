-- PBI-83: what a receipt, a deposit slip and a credit note against an opening bill print about the company,
-- the customer and the bank account is kept on the record. Pre-launch, so nothing is filled: a database holding
-- such rows is recreated.

-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.receipts ADD COLUMN seller jsonb NOT NULL, ADD COLUMN buyer jsonb NOT NULL;

-- A draft slip prints today's company and account; depositing it fixes both.
ALTER TABLE orders.deposit_slips ADD COLUMN seller jsonb, ADD COLUMN bank_account jsonb;
ALTER TABLE orders.deposit_slips
    ADD CONSTRAINT chk_deposit_slips_printed
        CHECK ((state = 'deposited') = (seller IS NOT NULL) AND (state = 'deposited') = (bank_account IS NOT NULL));

-- A note against an invoice prints the invoice's parties; one against an opening bill keeps its own.
ALTER TABLE orders.credit_notes ADD COLUMN seller jsonb, ADD COLUMN buyer jsonb;
ALTER TABLE orders.credit_notes
    ADD CONSTRAINT chk_credit_notes_parties
        CHECK ((opening_receivable_id IS NULL) = (seller IS NULL) AND (opening_receivable_id IS NULL) = (buyer IS NULL));

-- +goose Down
SET LOCAL lock_timeout = '5s';
LOCK TABLE orders.receipts, orders.deposit_slips, orders.credit_notes IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.receipts)
       OR EXISTS (SELECT 1 FROM orders.deposit_slips WHERE state = 'deposited')
       OR EXISTS (SELECT 1 FROM orders.credit_notes WHERE opening_receivable_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot roll back: sales documents hold what they were issued with, which would be lost';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END $$;
-- +goose StatementEnd
ALTER TABLE orders.credit_notes DROP CONSTRAINT chk_credit_notes_parties, DROP COLUMN seller, DROP COLUMN buyer;
ALTER TABLE orders.deposit_slips DROP CONSTRAINT chk_deposit_slips_printed, DROP COLUMN seller, DROP COLUMN bank_account;
ALTER TABLE orders.receipts DROP COLUMN seller, DROP COLUMN buyer;
