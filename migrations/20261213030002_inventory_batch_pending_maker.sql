-- As a product (20261213030001), a batch row of a workbook import names its maker by the source key of a
-- supplier row (manufacturer_key). A batch whose supplier is held lands at once with no supplier_id and
-- the maker name and licence gaps. pending_maker_key is the supplier key it waits on: when Purchase
-- lands the supplier, Inventory sets what the import would have set had the supplier been present (the
-- supplier, the maker name, the licence beside the same maker) and clears the key; a person naming the
-- maker by hand clears it too, so a hand edit always wins (ADR 0084 addendum 2026-12-13).
--
-- Pre-launch: no existing row is touched (no backfill). Read and written only by Inventory.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.batches
    ADD COLUMN pending_maker_key text NULL,
    ADD CONSTRAINT chk_batches_pending_maker_key_length CHECK (pending_maker_key IS NULL OR char_length(pending_maker_key) BETWEEN 1 AND 200);
CREATE INDEX idx_batches_pending_maker_key ON inventory.batches (tenant_id, pending_maker_key) WHERE pending_maker_key IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Dropping the column forgets which supplier an imported batch waits on: the Down refuses while any
-- waits (roll forward instead). is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.batches WHERE pending_maker_key IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261213030002 down: a batch waits on its maker (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX inventory.idx_batches_pending_maker_key;
ALTER TABLE inventory.batches
    DROP CONSTRAINT chk_batches_pending_maker_key_length,
    DROP COLUMN pending_maker_key;
-- +goose StatementEnd
