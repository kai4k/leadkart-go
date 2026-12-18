-- +goose Up
-- +goose StatementBegin

-- Marketplace catalogue (staff, w2 Task 15): one ordered index per offered sort of the catalogue list, and who changed a tier
-- last. The catalogue lists every lead (listed or not, open or sold out), so these are plain indexes: the browse's are partial
-- over the open, listed leads. a (listing_state, sort key, id) index per sort holds the listing-state filter: an equality there keeps the walk in order.
CREATE INDEX IF NOT EXISTS idx_pl_cat_verified ON platform.platform_leads (last_verified_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_pl_cat_state_verified ON platform.platform_leads (listing_state, last_verified_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_pl_cat_bought ON platform.platform_leads (purchase_count DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_pl_cat_slots ON platform.platform_leads (slots_left, id);
CREATE INDEX IF NOT EXISTS idx_pl_cat_state_bought ON platform.platform_leads (listing_state, purchase_count DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_pl_cat_state_slots ON platform.platform_leads (listing_state, slots_left, id);

ALTER TABLE platform.lead_tiers
    ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN IF NOT EXISTS updated_by uuid;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- ADR-0065: the tier's change stamp is dropped with the staff tier admin it serves; the three tiers and their values stay.
ALTER TABLE platform.lead_tiers DROP COLUMN IF EXISTS updated_by, DROP COLUMN IF EXISTS updated_at;
DROP INDEX IF EXISTS platform.idx_pl_cat_state_slots;
DROP INDEX IF EXISTS platform.idx_pl_cat_state_bought;
DROP INDEX IF EXISTS platform.idx_pl_cat_slots;
DROP INDEX IF EXISTS platform.idx_pl_cat_bought;
DROP INDEX IF EXISTS platform.idx_pl_cat_state_verified;
DROP INDEX IF EXISTS platform.idx_pl_cat_verified;

-- +goose StatementEnd
