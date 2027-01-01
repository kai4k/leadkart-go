-- Inventory module — the reads behind the Home summary (web contract A-1). Read-only,
-- tenant-scoped by RLS and by the tenant_id predicate. Every statement is bounded by the
-- LIVE stock (partial indexes, migration 20261126100017) or by the catalogue, never by
-- every batch ever received.
--
-- A product named by a row or an asked id is the product key probe (the module's one shape, described
-- at ListProductFacts in products.sql): a LATERAL that fixes only the product's id, LIMIT 1, with the
-- company check outside it.

-- name: HomeStockExpiry :many
-- Batches that still hold units not set apart and are expired (printed expiry before
-- today) or inside their product's alert threshold: how many of each kind in all, and the
-- first per_kind of each, soonest expiry first. `horizon` (a year out) lets the stocked-
-- batch index bound the walk; the per-product threshold then decides. Driven by that index,
-- each batch's product a key probe: as a plain join the generic plan walked the company's
-- catalogue and ANDed each product's batches with the company's whole stocked range.
SELECT kind, batch_id, product_id, product_name, batch_number, expiry_date, quantity, total
FROM (
    SELECT k.kind,
           b.id AS batch_id, b.product_id, p.name AS product_name, COALESCE(b.batch_number, b.source_key, '')::text AS batch_number, b.expiry_date,
           (b.quantity_on_hand - b.quantity_quarantined)::bigint AS quantity,
           (count(*) OVER (PARTITION BY k.kind))::bigint AS total,
           row_number() OVER (PARTITION BY k.kind ORDER BY b.expiry_date, b.id) AS rn
    FROM   inventory.batches b
    CROSS  JOIN LATERAL (
               SELECT (CASE WHEN b.expiry_date < sqlc.arg('today')::date THEN 'batch_expired' ELSE 'batch_expiring' END)::text AS kind
           ) k
    CROSS  JOIN LATERAL (
               SELECT pr.tenant_id, pr.name, pr.expiry_alert_threshold_days FROM inventory.products pr
               WHERE  pr.id = b.product_id
               LIMIT  1
           ) p
    WHERE  b.tenant_id = sqlc.arg('tenant_id')
    AND    p.tenant_id = sqlc.arg('tenant_id')::uuid
    AND    b.quantity_on_hand - b.quantity_quarantined > 0
    AND    b.expiry_date <= sqlc.arg('horizon')::date
    AND    b.expiry_date <= sqlc.arg('today')::date + p.expiry_alert_threshold_days
) alerts
WHERE rn <= sqlc.arg('per_kind')::int
ORDER BY kind, rn;

-- name: HomeStockHeld :many
-- Batches with units set apart in quarantine ("not for sale"): the count in all and the
-- first per_kind, soonest expiry first (idx_batches_tenant_held), each batch's product a key
-- probe: as a plain join, a generic plan read the company's products per batch.
SELECT b.id AS batch_id, b.product_id, p.name AS product_name, COALESCE(b.batch_number, b.source_key, '')::text AS batch_number, b.expiry_date,
       b.quantity_quarantined AS quantity,
       (count(*) OVER ())::bigint AS total
FROM   inventory.batches b
CROSS  JOIN LATERAL (
    SELECT pr.tenant_id, pr.name FROM inventory.products pr
    WHERE  pr.id = b.product_id
    LIMIT  1
) p
WHERE  b.tenant_id = sqlc.arg('tenant_id')
AND    p.tenant_id = sqlc.arg('tenant_id')::uuid
AND    b.quantity_quarantined > 0
ORDER  BY b.expiry_date, b.id
LIMIT  sqlc.arg('per_kind');

-- name: HomeStockLow :many
-- Active products under their reorder level, counting only sellable units (on hand less
-- quarantined, expiry not before min_sellable, an MRP and a batch number: what FEFO may reserve): how many in all and the lowest per_kind
-- first. on_order_qty[i] units of on_order_ids[i] count towards the level, so a product covered by open
-- purchase orders takes no slot of the reorder suggestions (the Home passes none). Bounded by the products that carry a reorder level. A product's batches are found by
-- the product alone: fk_batches_product_same_tenant (product_id, tenant_id) makes every batch of
-- p p's company's, and with `b.tenant_id = p.tenant_id` the generic plan ANDed each product's
-- batches with the company's whole stocked range.
SELECT product_id, product_name, stock_on_hand, reorder_level, total
FROM (
    SELECT p.id AS product_id, p.name AS product_name, p.reorder_level::bigint AS reorder_level,
           COALESCE(SUM(b.quantity_on_hand - b.quantity_quarantined), 0)::bigint AS stock_on_hand,
           (count(*) OVER ())::bigint AS total
    FROM   inventory.products p
    LEFT   JOIN inventory.batches b
           ON  b.product_id = p.id
           AND b.quantity_on_hand - b.quantity_quarantined > 0
           AND b.expiry_date >= sqlc.arg('min_sellable')::date
           AND b.mrp_paise IS NOT NULL
           AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL
    WHERE  p.tenant_id = sqlc.arg('tenant_id')
    AND    p.is_active
    AND    p.reorder_level > 0
    GROUP  BY p.id, p.name, p.reorder_level
    HAVING COALESCE(SUM(b.quantity_on_hand - b.quantity_quarantined), 0)
           + COALESCE((sqlc.arg('on_order_qty')::bigint[])[array_position(sqlc.arg('on_order_ids')::uuid[], p.id)], 0)
           < p.reorder_level
) low
ORDER BY stock_on_hand, product_id
LIMIT sqlc.arg('per_kind');

-- name: HomeProductNames :many
-- The names of the given products: a primary-key lookup per id, one call per Home, driven by
-- the ids, one product key probe each: as `tenant_id = $1 AND id = ANY($2)` both plans walked the
-- company's whole range of idx_products_tenant_created_keyset with the ids as an index filter,
-- as a plain join the generic plan hashed the company's products (review RG1-I4, both found by
-- planning it on a realistic company), and with the company check inside the probe a generic
-- plan beside a long tail of one-product companies served it from that keyset index.
SELECT p.id, p.name
FROM   unnest(sqlc.arg('ids')::uuid[]) AS x(id)
CROSS  JOIN LATERAL (
    SELECT pr.id, pr.tenant_id, pr.name
    FROM   inventory.products pr
    WHERE  pr.id = x.id
    LIMIT  1
) p
WHERE  p.tenant_id = sqlc.arg('tenant_id')::uuid;
