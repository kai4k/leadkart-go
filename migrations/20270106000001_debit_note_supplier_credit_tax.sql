-- The supplier's credit note keeps its value and tax by rate: the purchase register and the ITC reversal read
-- them, on its date (PBI-87b). A credit note already recorded takes the debit note's own rows.

-- +goose Up
ALTER TABLE purchase.debit_notes ADD COLUMN supplier_credit_tax jsonb NULL;
UPDATE purchase.debit_notes d SET supplier_credit_tax = (
    SELECT jsonb_agg(to_jsonb(r))
    FROM (SELECT (l.e->>'gst_rate_bps')::int AS gst_rate_bps, coalesce((l.e->>'itc_ineligible')::boolean, false) AS itc_ineligible,
                 sum((l.e->>'taxable_paise')::bigint) AS taxable_paise, sum((l.e->>'cgst_paise')::bigint) AS cgst_paise,
                 sum((l.e->>'sgst_paise')::bigint) AS sgst_paise, sum((l.e->>'igst_paise')::bigint) AS igst_paise
          FROM jsonb_array_elements(d.lines) AS l(e)
          GROUP BY 1, 2) r)
WHERE d.supplier_credit_date IS NOT NULL;
ALTER TABLE purchase.debit_notes ADD CONSTRAINT debit_notes_credit_note_has_tax
    CHECK ((supplier_credit_date IS NULL) = (supplier_credit_tax IS NULL));

-- +goose Down
ALTER TABLE purchase.debit_notes DROP COLUMN supplier_credit_tax;
