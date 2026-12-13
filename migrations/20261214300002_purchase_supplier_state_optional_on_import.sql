-- A supplier row of a workbook import may come with neither a GSTIN nor a State: MARG leaves the state of
-- many small parties empty (owner, 2026-12-14: "leave notes to fix for the things we can not find in
-- MARG"; ADR 0081, amendment "a row that only lacks data lands"). Such a supplier lands incomplete,
-- its state_code '' and `state` named in missing_fields; goods may still come in from it, but no bill,
-- debit note or job-work challan is made until a person sets the state (supplier.RequireStateToPurchase):
-- each takes the place of supply from it. A supplier made by hand still has one (the domain requires it),
-- and a supplier with a GSTIN always has the GSTIN's state.
--
-- A missing state is '' as a missing licence is in this table (drug_licence, mfg_licence): the gaps of a
-- supplier read alike. The CHECK keeps a present state to two digits.
--
-- Pre-launch: no existing row is touched (no backfill). The Down refuses while any supplier has no state:
-- a rollback must not invent one (roll forward instead).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.suppliers
    DROP CONSTRAINT suppliers_state_code_check,
    ADD CONSTRAINT suppliers_state_code_check CHECK (state_code = '' OR state_code ~ '^[0-9]{2}$'),
    ADD CONSTRAINT chk_suppliers_state_with_gstin CHECK (gstin IS NULL OR state_code <> '');

COMMENT ON COLUMN purchase.suppliers.state_code IS
    'The GST state code (the GSTIN''s when there is one). Empty only on an imported supplier that had neither a GSTIN nor a State: no bill, debit note or job-work challan is made until it is set.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.suppliers WHERE state_code = '') THEN
        RAISE EXCEPTION 'migration 20261214300002 down: a supplier has no state (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

COMMENT ON COLUMN purchase.suppliers.state_code IS NULL;

ALTER TABLE purchase.suppliers
    DROP CONSTRAINT chk_suppliers_state_with_gstin,
    DROP CONSTRAINT suppliers_state_code_check,
    ADD CONSTRAINT suppliers_state_code_check CHECK (state_code ~ '^[0-9]{2}$');
-- +goose StatementEnd
