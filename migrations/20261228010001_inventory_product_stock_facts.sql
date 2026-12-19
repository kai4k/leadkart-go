-- Each product's stock facts (lists design: Medicines sorts and filters on stock).
--
-- A projection of inventory.batches, one row per product, recomputed from the live batches by
-- Inventory's own subscribers on every event that can change them. The medicines list reads it so that
-- sorting by stock, expiry or value walks an index instead of adding up a company's batches.
--
--   on_hand            units held, reserved and set apart included
--   nearest_expiry     earliest expiry date among batches with units not set apart; NULL when none
--   stock_value_paise  units not set apart at each batch's PURCHASE price (not MRP); an unpriced batch adds 0
--   quarantined_qty    units set apart
--
-- Tenant-scoped, RLS + FORCE. No author column: a projection, not a human action.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE inventory.product_stock_facts (
    tenant_id         uuid        NOT NULL,
    product_id        uuid        NOT NULL,
    on_hand           bigint      NOT NULL,
    nearest_expiry    date,
    stock_value_paise bigint      NOT NULL,
    quarantined_qty   bigint      NOT NULL,
    updated_at        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, product_id)
);

CREATE INDEX idx_inventory_product_stock_facts_tenant_on_hand
    ON inventory.product_stock_facts (tenant_id, on_hand, product_id);
CREATE INDEX idx_inventory_product_stock_facts_tenant_nearest_expiry
    ON inventory.product_stock_facts (tenant_id, nearest_expiry, product_id) WHERE nearest_expiry IS NOT NULL;
CREATE INDEX idx_inventory_product_stock_facts_tenant_no_expiry
    ON inventory.product_stock_facts (tenant_id, product_id) WHERE nearest_expiry IS NULL;
CREATE INDEX idx_inventory_product_stock_facts_tenant_stock_value
    ON inventory.product_stock_facts (tenant_id, stock_value_paise, product_id);

ALTER TABLE inventory.product_stock_facts ENABLE ROW LEVEL SECURITY;
ALTER TABLE inventory.product_stock_facts FORCE ROW LEVEL SECURITY;

CREATE POLICY product_stock_facts_select ON inventory.product_stock_facts
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY product_stock_facts_insert ON inventory.product_stock_facts
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY product_stock_facts_update ON inventory.product_stock_facts
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE inventory.product_stock_facts IS
    'Projection of inventory.batches per product, recomputed by Inventory subscribers. stock_value_paise is at purchase price. Tenant-scoped, FORCE RLS.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS inventory.product_stock_facts CASCADE;

-- +goose StatementEnd
