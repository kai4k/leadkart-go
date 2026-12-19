-- LeadKart Go — the invoice round-off a debit note carries back.
--
--   * debit_notes.round_off_paise — the bill's round-off (signed), on the note that debits the last units of
--     its bill, so a fully returned bill owes nothing and a failed note restores what it took.
--   * amount                      — now also adds it.
--
-- debit_notes_check is dropped only to be re-added with the new term; no row is lost (ADR 0071).
--
-- The Down refuses while a note carries a round-off (roll forward).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.debit_notes
    ADD COLUMN round_off_paise bigint NOT NULL DEFAULT 0
        CONSTRAINT purchase_debit_notes_round_off_check CHECK (round_off_paise BETWEEN -10000 AND 10000
            AND (round_off_paise = 0 OR (bill_id IS NOT NULL AND reason <> 'rate_difference'))),
    DROP CONSTRAINT debit_notes_check,
    ADD CONSTRAINT debit_notes_check CHECK (amount_paise = taxable_paise + cgst_paise + sgst_paise + igst_paise + round_off_paise);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.debit_notes WHERE round_off_paise <> 0) THEN
        RAISE EXCEPTION 'migration 20261230160000 down: a debit note carries a round-off (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.debit_notes
    DROP CONSTRAINT debit_notes_check,
    ADD CONSTRAINT debit_notes_check CHECK (amount_paise = taxable_paise + cgst_paise + sgst_paise + igst_paise),
    DROP COLUMN round_off_paise;
-- +goose StatementEnd
