-- LeadKart Go — line discounts, header charges and TCS on a purchase bill (plan W1 Task 8).
--
--   * bills.charges   — the invoice header's freight, packing, insurance and other charges, each with its
--                       own GST slab and tax by head ([] when the invoice has none).
--   * discount_paise  — the line discounts in total (the lines carry their own).
--   * charges_taxable_paise / charges_exempt_paise — charges with and without GST; the taxable ones are
--                       already inside taxable_paise.
--   * tcs_paise       — tax collected at source, outside GST.
--   * total           — now also adds the exempt charges and TCS.
--
-- bills_check1 is dropped only to be re-added with the two new terms; no row is lost (ADR 0071).
--
-- The Down refuses while a bill carries a discount, a charge or TCS (roll forward).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.bills
    ADD COLUMN charges               jsonb  NOT NULL DEFAULT '[]',
    ADD COLUMN discount_paise        bigint NOT NULL DEFAULT 0 CHECK (discount_paise >= 0),
    ADD COLUMN charges_taxable_paise bigint NOT NULL DEFAULT 0 CHECK (charges_taxable_paise >= 0),
    ADD COLUMN charges_exempt_paise  bigint NOT NULL DEFAULT 0 CHECK (charges_exempt_paise >= 0),
    ADD COLUMN tcs_paise             bigint NOT NULL DEFAULT 0 CHECK (tcs_paise >= 0),
    DROP CONSTRAINT bills_check1,
    ADD CONSTRAINT bills_check1 CHECK (total_paise = taxable_paise + cgst_paise + sgst_paise + igst_paise
                                                   + charges_exempt_paise + tcs_paise + round_off_paise);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.bills
               WHERE charges <> '[]'::jsonb OR discount_paise > 0 OR charges_taxable_paise > 0 OR charges_exempt_paise > 0 OR tcs_paise > 0) THEN
        RAISE EXCEPTION 'migration 20261230120000 down: a purchase bill carries a discount, a charge or TCS (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.bills
    DROP CONSTRAINT bills_check1,
    ADD CONSTRAINT bills_check1 CHECK (total_paise = taxable_paise + cgst_paise + sgst_paise + igst_paise + round_off_paise),
    DROP COLUMN tcs_paise, DROP COLUMN charges_exempt_paise, DROP COLUMN charges_taxable_paise, DROP COLUMN discount_paise, DROP COLUMN charges;
-- +goose StatementEnd
