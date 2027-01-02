-- PBI-87a: a wrong credit note is reversed by a customer debit note that names it. It is a row of the same table with
-- every amount negated, so sums over a bill's notes come out right; neither row is edited. While Inventory has not taken
-- the returned goods out again, the request waits on the note's restock row.

-- The kind lists and amount signs widen; no data is deleted (ADR 0070).
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.credit_notes
    ADD COLUMN reverses_credit_note_id uuid NULL,
    ADD CONSTRAINT fk_orders_credit_notes_reverses FOREIGN KEY (tenant_id, reverses_credit_note_id)
        REFERENCES orders.credit_notes (tenant_id, id),
    DROP CONSTRAINT credit_notes_number_kind_check,
    ADD CONSTRAINT credit_notes_number_kind_check CHECK (number_kind IN ('credit_note','cancellation_note','debit_note')),
    ADD CONSTRAINT chk_credit_notes_debit_note_reverses
        CHECK ((number_kind = 'debit_note') = (reverses_credit_note_id IS NOT NULL)),
    DROP CONSTRAINT credit_notes_amount_paise_check,
    DROP CONSTRAINT credit_notes_taxable_value_paise_check,
    DROP CONSTRAINT credit_notes_cgst_paise_check,
    DROP CONSTRAINT credit_notes_sgst_paise_check,
    DROP CONSTRAINT credit_notes_igst_paise_check,
    ADD CONSTRAINT credit_notes_sign_check CHECK (
        CASE WHEN number_kind = 'debit_note'
             THEN amount_paise <= 0 AND taxable_value_paise <= 0 AND cgst_paise <= 0 AND sgst_paise <= 0 AND igst_paise <= 0
             ELSE amount_paise >= 0 AND taxable_value_paise >= 0 AND cgst_paise >= 0 AND sgst_paise >= 0 AND igst_paise >= 0
        END);

ALTER TABLE orders.invoice_number_sequences
    DROP CONSTRAINT invoice_number_sequences_kind_check,
    ADD CONSTRAINT invoice_number_sequences_kind_check CHECK (kind IN ('invoice','credit_note','cancellation_note','debit_note'));

ALTER TABLE orders.credit_note_restocks
    ADD COLUMN reversal_request_id   uuid        NULL,
    ADD COLUMN reversal_requested_at timestamptz NULL,
    ADD COLUMN reversal_requested_by uuid        NULL,
    ADD COLUMN reversal_operator_person_id uuid  NULL,
    ADD COLUMN reversal_reason       text        NULL CHECK (char_length(reversal_reason) <= 1000),
    ADD COLUMN reversal_refusal      text        NULL,
    ADD CONSTRAINT chk_credit_note_restocks_reversal CHECK (
        (reversal_request_id IS NULL) = (reversal_requested_at IS NULL)
        AND (reversal_request_id IS NULL) = (reversal_requested_by IS NULL)
        AND (reversal_request_id IS NULL) = (reversal_reason IS NULL));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.credit_note_restocks
    DROP COLUMN reversal_request_id,
    DROP COLUMN reversal_requested_at,
    DROP COLUMN reversal_requested_by,
    DROP COLUMN reversal_operator_person_id,
    DROP COLUMN reversal_reason,
    DROP COLUMN reversal_refusal;
-- NOT VALID: debit notes stay as written (ADR 0071).
ALTER TABLE orders.invoice_number_sequences
    DROP CONSTRAINT invoice_number_sequences_kind_check,
    ADD CONSTRAINT invoice_number_sequences_kind_check CHECK (kind IN ('invoice','credit_note','cancellation_note')) NOT VALID;
ALTER TABLE orders.credit_notes
    DROP CONSTRAINT credit_notes_sign_check,
    DROP CONSTRAINT chk_credit_notes_debit_note_reverses,
    DROP CONSTRAINT credit_notes_number_kind_check,
    ADD CONSTRAINT credit_notes_number_kind_check CHECK (number_kind IN ('credit_note','cancellation_note')) NOT VALID,
    ADD CONSTRAINT credit_notes_amount_paise_check CHECK (amount_paise >= 0) NOT VALID,
    ADD CONSTRAINT credit_notes_taxable_value_paise_check CHECK (taxable_value_paise >= 0) NOT VALID,
    ADD CONSTRAINT credit_notes_cgst_paise_check CHECK (cgst_paise >= 0) NOT VALID,
    ADD CONSTRAINT credit_notes_sgst_paise_check CHECK (sgst_paise >= 0) NOT VALID,
    ADD CONSTRAINT credit_notes_igst_paise_check CHECK (igst_paise >= 0) NOT VALID,
    DROP COLUMN reverses_credit_note_id;
-- +goose StatementEnd
