-- LeadKart Go — debit note limits.
--
--   * debit_notes.over_bill_paise — what the named bill no longer owed of the note's amount; it is held as
--     credit (unapplied_paise).
--   * taxable_paise, amount_paise — may be 0: units nobody billed go back as stock only.
--   * debit_notes.lines — a line written before lines kept their value gets qty x rate, so it is not
--     read as stock only.
--
-- The checks are dropped only to be re-added wider; no row is lost (ADR 0071).
--
-- The Down refuses while a note uses either (roll forward).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.debit_notes
    ADD COLUMN over_bill_paise bigint NOT NULL DEFAULT 0
        CONSTRAINT purchase_debit_notes_over_bill_check CHECK (over_bill_paise >= 0 AND over_bill_paise <= amount_paise
            AND (over_bill_paise = 0 OR bill_id IS NOT NULL)),
    DROP CONSTRAINT debit_notes_taxable_paise_check,
    ADD CONSTRAINT debit_notes_taxable_paise_check CHECK (taxable_paise >= 0),
    DROP CONSTRAINT debit_notes_amount_paise_check,
    ADD CONSTRAINT debit_notes_amount_paise_check CHECK (amount_paise >= 0),
    DROP CONSTRAINT purchase_debit_notes_unapplied_check,
    ADD CONSTRAINT purchase_debit_notes_unapplied_check CHECK (unapplied_paise = 0
        OR (status = 'issued' AND (bill_id IS NULL OR over_bill_paise > 0)));
-- +goose StatementEnd

-- +goose StatementBegin
-- is_platform lets the backfill see every company's rows under FORCE RLS.
DO $backfill$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    UPDATE purchase.debit_notes d
    SET lines = (SELECT jsonb_agg(CASE WHEN l ? 'taxable_paise' THEN l
                     ELSE l || jsonb_build_object('taxable_paise', (l ->> 'qty')::bigint * (l ->> 'rate_paise')::bigint) END ORDER BY n)
                 FROM jsonb_array_elements(d.lines) WITH ORDINALITY AS t(l, n))
    WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(d.lines) l WHERE NOT l ? 'taxable_paise');
    PERFORM set_config('app.is_platform', '', true);
END
$backfill$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.debit_notes WHERE over_bill_paise <> 0 OR taxable_paise = 0) THEN
        RAISE EXCEPTION 'migration 20261231900950 down: a debit note holds credit over its bill or carries no money (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.debit_notes
    DROP CONSTRAINT purchase_debit_notes_unapplied_check,
    ADD CONSTRAINT purchase_debit_notes_unapplied_check CHECK (unapplied_paise = 0 OR (bill_id IS NULL AND status = 'issued')),
    DROP CONSTRAINT debit_notes_taxable_paise_check,
    ADD CONSTRAINT debit_notes_taxable_paise_check CHECK (taxable_paise > 0),
    DROP CONSTRAINT debit_notes_amount_paise_check,
    ADD CONSTRAINT debit_notes_amount_paise_check CHECK (amount_paise > 0),
    DROP COLUMN over_bill_paise;
-- +goose StatementEnd
