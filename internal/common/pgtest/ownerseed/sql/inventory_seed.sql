-- Test-only seeds and probes of the inventory tables, run as the schema owner (or under a tenant's RLS where the test says so).

-- name: SeedRealisticProducts :exec
-- A company (md5('io0'), 300 products, one in ten with a reorder level) beside twenty others of 100.
INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, reorder_level, created_at, updated_at, created_by_membership_id)
SELECT md5('ip' || c.id || g)::uuid, c.id, 'SKU-' || g, 'Product ' || g, 'Tablet', '10', '3004', 500,
       CASE WHEN g % 10 = 0 THEN 500 ELSE 0 END, timestamptz '2024-01-01', timestamptz '2024-01-01', gen_random_uuid()
FROM (SELECT md5('io' || k)::uuid AS id, CASE WHEN k = 0 THEN 300 ELSE 100 END AS n FROM generate_series(0, 20) k) c
CROSS JOIN LATERAL generate_series(1, c.n) g;

-- name: SeedRealisticBatches :exec
-- 20 batches over three years of receipts for each product of SeedRealisticProducts, most sold out, some expired, some held.
INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date, manufacturer_name,
                               manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_quarantined, created_at, updated_at, created_by_membership_id)
SELECT gen_random_uuid(), md5('ip' || c.id || g)::uuid, c.id, 'B' || g || '-' || k, date '2024-01-01' + k * 50,
       (date_trunc('month', date '2025-06-01' + k * 50 + (g % 40)) + interval '1 month - 1 day')::date, 'Acme', 'ML-1', 1000, 500,
       CASE WHEN k > 17 THEN 50 WHEN k >= 10 AND g % 5 = 0 THEN 5 ELSE 0 END, CASE WHEN k = 20 AND g % 25 = 0 THEN 10 ELSE 0 END,
       timestamptz '2024-01-01', timestamptz '2024-01-01', gen_random_uuid()
FROM (SELECT md5('io' || k)::uuid AS id, CASE WHEN k = 0 THEN 300 ELSE 100 END AS n FROM generate_series(0, 20) k) c
CROSS JOIN LATERAL generate_series(1, c.n) g CROSS JOIN generate_series(1, 20) k;

-- name: RealisticStockProductIDs :many
-- The first five products of a company SeedRealisticProducts seeded.
SELECT md5('ip' || sqlc.arg(tenant_id)::text::uuid || g)::uuid::text FROM generate_series(1, 5) g;

-- name: SeedPricedProducts :exec
-- 12,000 products over the big six companies md5('pp' || 0..5).
INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps,
        default_sale_rate_paise, created_at, updated_at, created_by_membership_id)
SELECT md5('ppp' || g)::uuid, md5('pp' || (g % 6))::uuid, 'SKU-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 500,
       900, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
FROM generate_series(1, 12000) g;

-- name: SeedPricedBatches :exec
INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
        manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_reserved, created_at, updated_at, created_by_membership_id)
SELECT md5('ppb' || g)::uuid, md5('ppp' || (g / 5))::uuid, md5('pp' || ((g / 5) % 6))::uuid, 'LOT-' || g,
       DATE '2025-01-01', DATE '2026-01-31' + ((g % 5) * 6 || ' months')::interval, 'Maker', 'LIC-1',
       1000 + (g % 5) * 10, 500, 100, CASE WHEN g % 7 = 0 THEN 100 ELSE 0 END, now(), now(), gen_random_uuid()
FROM generate_series(5, 60004) g;

-- name: PricedProductIDs :many
-- Twenty products of the company md5('pp0') (every sixth), the ids a quote asks for.
SELECT md5('ppp' || g)::uuid::text FROM generate_series(6, 120, 6) g;

-- name: SeedKeyProbeProducts :exec
-- 300 products of the company md5('pk0').
INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps,
        default_sale_rate_paise, created_at, updated_at, created_by_membership_id)
SELECT md5('pkp' || g)::uuid, md5('pk0')::uuid, 'SKU-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 500,
       900, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
FROM generate_series(1, 300) g;

-- name: SeedKeyProbeBatches :exec
INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
        manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
SELECT md5('pkb' || g || '-' || k)::uuid, md5('pkp' || g)::uuid, md5('pk0')::uuid, 'LOT-' || g || '-' || k,
       DATE '2025-01-01', DATE '2026-01-31' + (k * 6 || ' months')::interval, 'Maker', 'LIC-1',
       1000 + k * 10, 500, 100, now(), now(), gen_random_uuid()
FROM generate_series(1, 300) g CROSS JOIN generate_series(0, 4) k;

-- name: KeyProbeProductIDs :many
-- Twenty of the company's products (every fifteenth).
SELECT md5('pkp' || g)::uuid::text FROM generate_series(15, 300, 15) g;

-- name: StockFactsOfProduct :one
-- The whole stored facts row of a product (no production read returns it whole).
SELECT on_hand::bigint AS on_hand, stock_value_paise::bigint AS stock_value_paise, quarantined_qty::bigint AS quarantined_qty
FROM inventory.product_stock_facts WHERE product_id = sqlc.arg(product_id)::text::uuid;

-- name: InsertStockMovementWithAuthors :exec
-- An inbound movement with the authors the test names (a membership, an operator person, both or neither), to meet chk_stock_movements_one_author.
INSERT INTO inventory.stock_movements
    (id, batch_id, product_id, tenant_id, type, quantity, quantity_on_hand_after, reason, actor_membership_id, operator_person_id, occurred_at)
VALUES (sqlc.arg(id)::text::uuid, sqlc.arg(batch_id)::text::uuid, sqlc.arg(product_id)::text::uuid, sqlc.arg(tenant_id)::text::uuid,
        'inbound', 1, 1, 'Opening stock', sqlc.narg(actor_membership_id)::text::uuid, sqlc.narg(operator_person_id)::text::uuid, now());

-- name: QuarantineBatchesOfProduct :exec
-- Writes a quarantined quantity the domain would refuse, to meet chk_batches_held_le_onhand.
UPDATE inventory.batches SET quantity_quarantined = sqlc.arg(quantity)::int WHERE product_id = sqlc.arg(product_id)::text::uuid;

-- name: SetExpiryOfBatchesOfProduct :exec
-- Writes an expiry the domain would refuse, to meet chk_batches_expiry_is_month_end.
UPDATE inventory.batches SET expiry_date = sqlc.arg(expiry)::date WHERE product_id = sqlc.arg(product_id)::text::uuid;
