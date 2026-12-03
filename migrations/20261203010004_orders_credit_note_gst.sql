-- A sales credit note carries its GST (review GOR-I6; ADR 0070, addendum of 2026-12-03, G5): the
-- invoice lines it credits (`lines`, with each line's HSN, rate, taxable value and heads, worked out on
-- the invoice's frozen place of supply by the shared tax rule), its taxable value, its CGST / SGST /
-- IGST and its round-off, so GSTR-1 table 9B can report it by head against the invoice and the
-- receivable reconciles with the per-head invoice. amount_paise stays the total credited to the
-- customer: taxable + heads + round-off, a CHECK.
--
-- The sales ledger's credit-note rows become one per credited line, with its product and its exact
-- taxable value (they were one row of an approximate pre-tax share).
--
-- Pre-launch: no backfill. The columns have no default, so a development database that already holds
-- credit notes fails here and is recreated (BFF_API_CHANGES 5k).

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.credit_notes
    ADD COLUMN taxable_value_paise bigint NOT NULL CHECK (taxable_value_paise > 0),
    ADD COLUMN cgst_paise          bigint NOT NULL CHECK (cgst_paise >= 0),
    ADD COLUMN sgst_paise          bigint NOT NULL CHECK (sgst_paise >= 0),
    ADD COLUMN igst_paise          bigint NOT NULL CHECK (igst_paise >= 0),
    ADD COLUMN round_off_paise     bigint NOT NULL CHECK (round_off_paise BETWEEN -50 AND 50),
    ADD COLUMN lines               jsonb  NOT NULL CHECK (jsonb_typeof(lines) = 'array' AND jsonb_array_length(lines) >= 1);

ALTER TABLE orders.credit_notes
    ADD CONSTRAINT orders_credit_notes_amount_check
        CHECK (amount_paise = taxable_value_paise + cgst_paise + sgst_paise + igst_paise + round_off_paise),
    ADD CONSTRAINT orders_credit_notes_heads_check
        CHECK (igst_paise = 0 OR (cgst_paise = 0 AND sgst_paise = 0));

COMMENT ON COLUMN orders.credit_notes.lines IS
    'The invoice lines credited: [{line, product_id, hsn_code, gst_rate_bps, taxable_value_paise, cgst_paise, sgst_paise, igst_paise}], each worked out on the invoice''s place of supply (GOR-I6).';
COMMENT ON COLUMN orders.sales_ledger.product_id IS
    'The product of an invoice line, or of a credited line on a credit note.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

COMMENT ON COLUMN orders.sales_ledger.product_id IS NULL;
ALTER TABLE orders.credit_notes
    DROP CONSTRAINT IF EXISTS orders_credit_notes_heads_check,
    DROP CONSTRAINT IF EXISTS orders_credit_notes_amount_check,
    DROP COLUMN IF EXISTS lines,
    DROP COLUMN IF EXISTS round_off_paise,
    DROP COLUMN IF EXISTS igst_paise,
    DROP COLUMN IF EXISTS sgst_paise,
    DROP COLUMN IF EXISTS cgst_paise,
    DROP COLUMN IF EXISTS taxable_value_paise;

-- +goose StatementEnd
