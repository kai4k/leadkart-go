-- A credit note line carries the packs it takes back, and returned packs whose value price corrections
-- already took back make a line, and a note, of no money (PBI-91; ADR 0070, which set the GST shape of a note).
--
-- Pre-launch: no backfill of units on existing lines.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE orders.credit_notes
    DROP CONSTRAINT credit_notes_amount_paise_check,
    DROP CONSTRAINT credit_notes_taxable_value_paise_check,
    ADD CONSTRAINT credit_notes_amount_paise_check CHECK (amount_paise >= 0),
    ADD CONSTRAINT credit_notes_taxable_value_paise_check CHECK (taxable_value_paise >= 0);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders.credit_notes
    DROP CONSTRAINT credit_notes_amount_paise_check,
    DROP CONSTRAINT credit_notes_taxable_value_paise_check,
    ADD CONSTRAINT credit_notes_amount_paise_check CHECK (amount_paise > 0),
    ADD CONSTRAINT credit_notes_taxable_value_paise_check CHECK (taxable_value_paise > 0);
-- +goose StatementEnd
