-- name: ListProductIDsOfBatches :many
SELECT DISTINCT product_id
FROM   inventory.batches
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id = ANY(sqlc.arg('batch_ids')::uuid[]);

-- name: LockProductStockFacts :exec
-- One transaction recomputes a product's facts at a time, so a recompute that read older batches can
-- never be written after a newer one (RecomputeProductStockFacts reads in its own, later snapshot).
-- The ids arrive sorted: two chunks lock in the same order.
SELECT pg_advisory_xact_lock(hashtextextended('inventory.product_stock_facts:' || id::text, 0))
FROM   unnest(sqlc.arg('product_ids')::uuid[]) AS id;

-- name: RecomputeProductStockFacts :exec
-- Writes each product's stock facts from its live batches. A product with no batch gets a row of zeroes.
INSERT INTO inventory.product_stock_facts AS f
       (tenant_id, product_id, on_hand, nearest_expiry, stock_value_paise, quarantined_qty, updated_at)
SELECT p.tenant_id, p.id,
       COALESCE(s.on_hand, 0)::bigint,
       s.nearest_expiry,
       COALESCE(s.stock_value_paise, 0)::bigint,
       COALESCE(s.quarantined_qty, 0)::bigint,
       now()
FROM   inventory.products p
CROSS  JOIN LATERAL (
           SELECT SUM(b.quantity_on_hand) AS on_hand,
                  MIN(b.expiry_date) FILTER (WHERE b.quantity_on_hand - b.quantity_quarantined > 0) AS nearest_expiry,
                  SUM((b.quantity_on_hand - b.quantity_quarantined) * COALESCE(b.purchase_price_paise, 0)) AS stock_value_paise,
                  SUM(b.quantity_quarantined) AS quarantined_qty
           FROM   inventory.batches b
           WHERE  b.tenant_id = p.tenant_id
           AND    b.product_id = p.id
       ) s
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    p.id = ANY(sqlc.arg('product_ids')::uuid[])
ON CONFLICT (tenant_id, product_id) DO UPDATE
SET    on_hand = EXCLUDED.on_hand,
       nearest_expiry = EXCLUDED.nearest_expiry,
       stock_value_paise = EXCLUDED.stock_value_paise,
       quarantined_qty = EXCLUDED.quarantined_qty,
       updated_at = EXCLUDED.updated_at;
