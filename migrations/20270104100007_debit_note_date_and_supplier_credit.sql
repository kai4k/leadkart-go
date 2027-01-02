-- A debit note has a business date and a reason in words, and the supplier's credit note answering it has its own
-- date and amount (PBI-87b). A note already issued is dated the business day (IST) it was entered.

-- +goose Up
ALTER TABLE purchase.debit_notes
    ADD COLUMN note_date             date   NULL,
    ADD COLUMN reason_text           text   NOT NULL DEFAULT '' CHECK (char_length(reason_text) <= 500),
    ADD COLUMN supplier_credit_date  date   NULL,
    ADD COLUMN supplier_credit_paise bigint NULL CHECK (supplier_credit_paise > 0);
UPDATE purchase.debit_notes SET note_date = (created_at AT TIME ZONE 'Asia/Kolkata')::date;
ALTER TABLE purchase.debit_notes ALTER COLUMN note_date SET NOT NULL;

-- +goose Down
ALTER TABLE purchase.debit_notes
    DROP COLUMN supplier_credit_paise,
    DROP COLUMN supplier_credit_date,
    DROP COLUMN reason_text,
    DROP COLUMN note_date;
