-- The company batch register walks one ordered index per sort under the list scan budget, and searches batch numbers by prefix.
--
-- 1. The expiry order is two segments, so two partial indexes of (tenant_id, key, id): dated by expiry, undated by id. They replace
--    idx_batches_tenant_expiry (tenant_id, expiry_date), which has no tiebreak.
-- 2. One index each for the stock-on-hand and received orders.
-- 3. The sellable expiry order, which the medicines list by nearest expiry walks, and the same batches by medicine, for the
--    step's probe of an earlier one (it must not read the sold-out batches).
-- 4. batch_number_key is the batch number as the prefix search compares it. The search is a residual of the walk (no index of its own).
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.batches
    ADD COLUMN batch_number_key text COLLATE "C" GENERATED ALWAYS AS (lower(btrim(batch_number))) STORED;

CREATE INDEX idx_inventory_batches_tenant_expiry ON inventory.batches (tenant_id, expiry_date, id) WHERE expiry_date IS NOT NULL;
CREATE INDEX idx_inventory_batches_tenant_undated ON inventory.batches (tenant_id, id) WHERE expiry_date IS NULL;
CREATE INDEX idx_inventory_batches_tenant_quantity ON inventory.batches (tenant_id, quantity_on_hand, id);
CREATE INDEX idx_inventory_batches_tenant_received ON inventory.batches (tenant_id, created_at, id);
CREATE INDEX idx_inventory_batches_tenant_sellable_expiry ON inventory.batches (tenant_id, expiry_date, product_id)
    WHERE mrp_paise IS NOT NULL AND batch_number IS NOT NULL AND quantity_on_hand - quantity_quarantined > 0;
CREATE INDEX idx_inventory_batches_tenant_product_sellable ON inventory.batches (tenant_id, product_id, expiry_date)
    WHERE mrp_paise IS NOT NULL AND batch_number IS NOT NULL AND quantity_on_hand - quantity_quarantined > 0;
DROP INDEX IF EXISTS inventory.idx_batches_tenant_expiry;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_batches_tenant_expiry ON inventory.batches (tenant_id, expiry_date ASC);
DROP INDEX IF EXISTS inventory.idx_inventory_batches_tenant_product_sellable;
DROP INDEX IF EXISTS inventory.idx_inventory_batches_tenant_sellable_expiry;
DROP INDEX IF EXISTS inventory.idx_inventory_batches_tenant_received;
DROP INDEX IF EXISTS inventory.idx_inventory_batches_tenant_quantity;
DROP INDEX IF EXISTS inventory.idx_inventory_batches_tenant_undated;
DROP INDEX IF EXISTS inventory.idx_inventory_batches_tenant_expiry;
ALTER TABLE inventory.batches DROP COLUMN IF EXISTS batch_number_key;

-- +goose StatementEnd
