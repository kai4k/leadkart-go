-- The medicines list sorts by name (lists design): a generated key, lower-cased, trimmed and in the C
-- collation, so the walk of its index orders without an expression (lower() is not leakproof, which would
-- keep the keyset out of the index condition under RLS).

-- +goose Up
-- +goose StatementBegin

SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.products
    ADD COLUMN name_key text COLLATE "C" GENERATED ALWAYS AS (lower(btrim(name))) STORED NOT NULL;

CREATE INDEX idx_inventory_products_tenant_name_key
    ON inventory.products (tenant_id, name_key, id);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS inventory.idx_inventory_products_tenant_name_key;
ALTER TABLE inventory.products DROP COLUMN IF EXISTS name_key;

-- +goose StatementEnd
