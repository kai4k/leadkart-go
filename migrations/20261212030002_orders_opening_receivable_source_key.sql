-- An opening receivable carries its own import key (conformance design 2026-12-12 §4.2.1, §4.3).
--
-- An entry a workbook import lands records the import's row key on the row itself: the record and its
-- claim are one insert, so they cannot diverge, and "known keys" (the spec's already_there) is a read of
-- this table. A unique partial index makes a key one entry per company; an entry made by hand has none.
-- (import_id already exists: the import that posted it.)
--
-- Pre-launch: nothing is backfilled. The Down migration fails, deliberately, while any entry carries a
-- key: dropping the column would lose the claim of a landed row.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.opening_receivables
    ADD COLUMN source_key text NULL,
    ADD CONSTRAINT chk_orders_opening_receivables_source_key
        CHECK (source_key IS NULL OR char_length(source_key) BETWEEN 1 AND 200);

CREATE UNIQUE INDEX uq_orders_opening_receivables_source_key
    ON orders.opening_receivables (tenant_id, source_key)
    WHERE source_key IS NOT NULL;

COMMENT ON COLUMN orders.opening_receivables.source_key IS
    'The workbook row key the entry landed from (an import); NULL for an entry posted by hand. One per company.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.opening_receivables WHERE source_key IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261212030002 down: opening receivables carry import keys (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.uq_orders_opening_receivables_source_key;
ALTER TABLE orders.opening_receivables
    DROP CONSTRAINT chk_orders_opening_receivables_source_key,
    DROP COLUMN source_key;
-- +goose StatementEnd
