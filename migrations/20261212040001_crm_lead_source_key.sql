-- A customer carries the key an import landed it under (conformance design 2026-12-12 §4.2.1: the
-- record is its own claim; Task C1, the `customers` kind of D5).
--
-- A workbook import lands a customer (a lead at stage converted, source imported) from a row keyed
-- source_key. The key and the import used to be claimed in the imports module's ledger, a second write
-- in another module's schema (R1). They are now two columns of the lead row itself, next to the
-- import_id the lead already carried: the record and its claim are one insert and cannot diverge, and
-- "is this key already there?" is a read of the leads. The unique partial index is the guard two
-- commits of one key race on: the second fails with a unique violation the repository answers as
-- crmlead.ErrSourceKeyTaken (the import's 409). A lead entered by hand or bought has neither column,
-- and one key may name a customer and a supplier, as before.
--
-- Pre-launch: nothing to backfill. A development database holding imported customers whose claims sit
-- in imports.source_keys is recreated.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.crm_leads
    ADD COLUMN source_key text NULL,
    ADD CONSTRAINT chk_crm_leads_source_key CHECK (source_key IS NULL OR char_length(source_key) BETWEEN 1 AND 200),
    -- both or neither: a key always names the import that landed it
    ADD CONSTRAINT chk_crm_leads_origin CHECK ((import_id IS NULL) = (source_key IS NULL));

CREATE UNIQUE INDEX uq_crm_leads_source_key
    ON crm.crm_leads (tenant_id, source_key)
    WHERE source_key IS NOT NULL;

COMMENT ON COLUMN crm.crm_leads.source_key IS
    'The key of the workbook row the customer was landed from (an import); NULL for a lead entered by hand or bought. Unique per company.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- The column holds the only copy of an imported customer's key: the Down refuses while any lead carries
-- one (a rollback never destroys it; roll forward instead). is_platform lets the check see every
-- company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM crm.crm_leads WHERE source_key IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261212040001 down: customers carry an import key (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS crm.uq_crm_leads_source_key;
ALTER TABLE crm.crm_leads
    DROP CONSTRAINT IF EXISTS chk_crm_leads_origin,
    DROP CONSTRAINT IF EXISTS chk_crm_leads_source_key,
    DROP COLUMN IF EXISTS source_key;
-- +goose StatementEnd
