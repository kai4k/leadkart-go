-- An opening payable carries the key an import landed it under (conformance design 2026-12-12 §4.2.1,
-- §4.3: the record is its own claim; Task P4).
--
-- import_id was always on the row; source_key is new. An import lands an opening payable from a row
-- keyed source_key; the key used to be claimed in the imports module's ledger, a second write in another
-- module's schema (R1). It is now a column of the row itself, so the record and its claim are one insert.
-- The unique partial index is the guard two commits of one key race on (the repository answers a unique
-- violation as openingpayable.ErrSourceKeyTaken, the import's 409). The natural-key indexes of
-- 20261211000001 stay: they are the other rule (one bill per supplier, number and date).
--
-- Pre-launch: nothing to backfill.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.opening_payables
    ADD COLUMN source_key text NULL,
    ADD CONSTRAINT chk_purchase_opening_payables_source_key CHECK (source_key IS NULL OR char_length(source_key) BETWEEN 1 AND 200);

CREATE UNIQUE INDEX uq_purchase_opening_payables_source_key
    ON purchase.opening_payables (tenant_id, source_key)
    WHERE source_key IS NOT NULL;

COMMENT ON COLUMN purchase.opening_payables.source_key IS
    'The key of the workbook row the entry was landed from; NULL for one posted without a key. Unique per company.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- The column holds the only copy of an imported entry's key: the Down refuses while any entry carries one
-- (roll forward instead). is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.opening_payables WHERE source_key IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261212010002 down: opening payables carry an import key (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS purchase.uq_purchase_opening_payables_source_key;
ALTER TABLE purchase.opening_payables
    DROP CONSTRAINT IF EXISTS chk_purchase_opening_payables_source_key,
    DROP COLUMN IF EXISTS source_key;
-- +goose StatementEnd
