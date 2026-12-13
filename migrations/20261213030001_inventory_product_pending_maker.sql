-- A product row of a workbook import may name its maker by the source key of a supplier row (manufacturer_key).
-- When that supplier has not landed (its row is held in the imports inbox) the product lands at once
-- without the link, and nothing recorded which supplier it waited on. pending_maker_key is that wait:
-- Inventory's own note of the supplier key the product's maker is. The relink subscriber (ADR 0081/0084
-- addendum) finds the products waiting on a key when Purchase lands the supplier, sets the maker to the
-- supplier's name and clears the key. A person who sets the maker by hand clears it too, so a hand edit
-- always wins. NULL for a product made by hand, one whose maker linked, or one that named no key.
--
-- Pre-launch: no existing row is touched (no backfill). The column is read and written only by Inventory.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.products
    ADD COLUMN pending_maker_key text NULL,
    ADD CONSTRAINT chk_products_pending_maker_key_length CHECK (pending_maker_key IS NULL OR char_length(pending_maker_key) BETWEEN 1 AND 200);
-- The relink reads a company's products by the keys a landed chunk names; partial, as few products wait.
CREATE INDEX idx_products_pending_maker_key ON inventory.products (tenant_id, pending_maker_key) WHERE pending_maker_key IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Dropping the column forgets which supplier an imported product waits on: the Down refuses while any
-- waits (a rollback never destroys business data; roll forward instead). is_platform lets the check see
-- every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.products WHERE pending_maker_key IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261213030001 down: a product waits on its maker (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX inventory.idx_products_pending_maker_key;
ALTER TABLE inventory.products
    DROP CONSTRAINT chk_products_pending_maker_key_length,
    DROP COLUMN pending_maker_key;
-- +goose StatementEnd
