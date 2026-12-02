-- GST 2.0 (in force from 22 September 2025) in the schema: every GST-rate column takes only the slabs
-- 0, 500, 1800 and 4000 basis points (0, 5, 18 and 40%), the one rate rule the domain already applies
-- (commercepolicy.IsGSTSlab). Pre-launch no rate from before GST 2.0 is kept anywhere, so the bounds
-- 0..10000 (products, the company rate list, the category defaults) and 0..2800 (purchase materials)
-- become the slab set, in this one migration (an earlier step that only widened the materials bound to
-- 4000 was folded in: GOR-M15). The CHECKs are replaced, not loosened: ADR 0070 and its addendum of
-- 2026-12-03, G1 (the slab set is the law, enforced in code and in the schema).
--
-- The category defaults seeded at the retired 12% (shared reference data, read by no rate today) move
-- to the medicines' 5%; Nutraceuticals stays at 18%. A development database holding a product at 12% is
-- recreated (pre-launch: no backfill, docs/BFF_API_CHANGES.md 5i).

-- +goose Up
-- +goose StatementBegin

UPDATE shared.product_category_gst_defaults SET default_gst_rate_bps = 500, updated_at = now()
WHERE  default_gst_rate_bps = 1200;

ALTER TABLE shared.product_category_gst_defaults DROP CONSTRAINT product_category_gst_defaults_default_gst_rate_bps_check;
ALTER TABLE shared.product_category_gst_defaults ADD CONSTRAINT product_category_gst_defaults_default_gst_rate_bps_check
    CHECK (default_gst_rate_bps IN (0, 500, 1800, 4000));

ALTER TABLE inventory.products DROP CONSTRAINT products_gst_rate_bps_check;
ALTER TABLE inventory.products ADD CONSTRAINT products_gst_rate_bps_check CHECK (gst_rate_bps IN (0, 500, 1800, 4000));

ALTER TABLE companysettings.gst_rates DROP CONSTRAINT gst_rates_rate_bps_check;
ALTER TABLE companysettings.gst_rates ADD CONSTRAINT gst_rates_rate_bps_check CHECK (rate_bps IN (0, 500, 1800, 4000));

ALTER TABLE purchase.materials DROP CONSTRAINT materials_gst_rate_bps_check;
ALTER TABLE purchase.materials ADD CONSTRAINT materials_gst_rate_bps_check CHECK (gst_rate_bps IN (0, 500, 1800, 4000));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE purchase.materials DROP CONSTRAINT materials_gst_rate_bps_check;
ALTER TABLE purchase.materials ADD CONSTRAINT materials_gst_rate_bps_check CHECK (gst_rate_bps BETWEEN 0 AND 2800) NOT VALID;

ALTER TABLE companysettings.gst_rates DROP CONSTRAINT gst_rates_rate_bps_check;
ALTER TABLE companysettings.gst_rates ADD CONSTRAINT gst_rates_rate_bps_check CHECK (rate_bps BETWEEN 0 AND 10000);

ALTER TABLE inventory.products DROP CONSTRAINT products_gst_rate_bps_check;
ALTER TABLE inventory.products ADD CONSTRAINT products_gst_rate_bps_check CHECK (gst_rate_bps BETWEEN 0 AND 10000);

ALTER TABLE shared.product_category_gst_defaults DROP CONSTRAINT product_category_gst_defaults_default_gst_rate_bps_check;
ALTER TABLE shared.product_category_gst_defaults ADD CONSTRAINT product_category_gst_defaults_default_gst_rate_bps_check
    CHECK (default_gst_rate_bps >= 0 AND default_gst_rate_bps <= 10000);

UPDATE shared.product_category_gst_defaults SET default_gst_rate_bps = 1200, updated_at = now()
WHERE  category IN ('General', 'Gynaecology', 'Paediatrics', 'Diabetic', 'Cardiac', 'Ortho', 'Nephrology', 'Ayurvedic')
  AND  default_gst_rate_bps = 500;

-- +goose StatementEnd
