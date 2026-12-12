-- A supplier carries the key an import landed it under (conformance design 2026-12-12 §4.2.1: the
-- record is its own claim; Task P2).
--
-- A workbook import lands a supplier from a row keyed source_key. The key and the import used to be
-- claimed in the imports module's ledger, a second write in another module's schema (R1). They are now
-- two columns of the supplier row itself, so the record and its claim are one insert and cannot
-- diverge, and "is this key already there?" is a read of the suppliers. The unique partial index is the
-- guard two commits of one key race on: the second fails with a unique violation the repository answers
-- as supplier.ErrSourceKeyTaken (the import's 409). A supplier entered by hand has neither column, and
-- one key may name a supplier and a product, as before.
--
-- Pre-launch: nothing to backfill. A development database holding imported suppliers whose claims sit
-- in imports.source_keys is recreated.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE purchase.suppliers
    ADD COLUMN import_id  uuid NULL,
    ADD COLUMN source_key text NULL,
    ADD CONSTRAINT chk_purchase_suppliers_source_key CHECK (source_key IS NULL OR char_length(source_key) BETWEEN 1 AND 200),
    -- both or neither: a key always names the import that landed it
    ADD CONSTRAINT chk_purchase_suppliers_origin CHECK ((import_id IS NULL) = (source_key IS NULL));

CREATE UNIQUE INDEX uq_purchase_suppliers_source_key
    ON purchase.suppliers (tenant_id, source_key)
    WHERE source_key IS NOT NULL;

COMMENT ON COLUMN purchase.suppliers.source_key IS
    'The key of the workbook row the supplier was landed from; NULL for one entered by hand. Unique per company.';
COMMENT ON COLUMN purchase.suppliers.import_id IS
    'The workbook import that landed the supplier; NULL for one entered by hand.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- The columns hold the only copy of an imported supplier's provenance: the Down refuses while any
-- supplier carries one (a rollback never destroys it; roll forward instead). is_platform lets the check
-- see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.suppliers WHERE source_key IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261212010001 down: suppliers carry an import origin (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS purchase.uq_purchase_suppliers_source_key;
ALTER TABLE purchase.suppliers
    DROP CONSTRAINT IF EXISTS chk_purchase_suppliers_origin,
    DROP CONSTRAINT IF EXISTS chk_purchase_suppliers_source_key,
    DROP COLUMN IF EXISTS source_key,
    DROP COLUMN IF EXISTS import_id;
-- +goose StatementEnd
