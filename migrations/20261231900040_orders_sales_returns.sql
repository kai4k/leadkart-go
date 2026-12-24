-- PBI-20: a credit note carries the batches it takes back (in `lines`), and goods billed before the books began here
-- are credited against their opening bill: such a note names the opening receivable and no invoice, and that
-- receivable then counts what was credited.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE orders.credit_notes ALTER COLUMN invoice_id DROP NOT NULL;
ALTER TABLE orders.credit_notes ADD COLUMN opening_receivable_id uuid;
ALTER TABLE orders.credit_notes
    ADD CONSTRAINT fk_orders_credit_notes_opening
        FOREIGN KEY (tenant_id, opening_receivable_id) REFERENCES orders.opening_receivables (tenant_id, id),
    ADD CONSTRAINT orders_credit_notes_one_document_check
        CHECK (num_nonnulls(invoice_id, opening_receivable_id) = 1);
CREATE INDEX idx_orders_credit_notes_tenant_opening ON orders.credit_notes (tenant_id, opening_receivable_id)
    WHERE opening_receivable_id IS NOT NULL;

ALTER TABLE orders.receivables DROP CONSTRAINT orders_receivables_opening_check;
ALTER TABLE orders.receivables ADD CONSTRAINT orders_receivables_opening_check
    CHECK (opening_receivable_id IS NULL OR (written_off_paise = 0 AND charges_paise = 0 AND in_cheques_paise = 0));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- NOT VALID: notes against opening bills and what they credited stay as written (ADR 0071).
ALTER TABLE orders.receivables DROP CONSTRAINT orders_receivables_opening_check;
ALTER TABLE orders.receivables ADD CONSTRAINT orders_receivables_opening_check
    CHECK (opening_receivable_id IS NULL
           OR (credited_paise = 0 AND written_off_paise = 0 AND charges_paise = 0 AND in_cheques_paise = 0)) NOT VALID;
DROP INDEX orders.idx_orders_credit_notes_tenant_opening;
ALTER TABLE orders.credit_notes DROP CONSTRAINT orders_credit_notes_one_document_check;
ALTER TABLE orders.credit_notes DROP CONSTRAINT fk_orders_credit_notes_opening;
ALTER TABLE orders.credit_notes DROP COLUMN opening_receivable_id;
-- +goose StatementEnd
