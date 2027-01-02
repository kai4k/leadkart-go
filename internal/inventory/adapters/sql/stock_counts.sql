-- Physical stock counts. Every statement names the tenant on top of RLS.

-- name: ListStockedBatchIDs :many
SELECT id
FROM   inventory.batches
WHERE  tenant_id = sqlc.arg('tenant_id') AND quantity_on_hand > 0
ORDER  BY id
LIMIT  sqlc.arg('limit');

-- name: InsertStockCount :exec
INSERT INTO inventory.stock_counts (id, tenant_id, state, started_by_membership_id, started_at)
VALUES ($1, $2, $3, $4, $5);

-- name: InsertStockCountLines :exec
INSERT INTO inventory.stock_count_lines (count_id, tenant_id, batch_id)
SELECT sqlc.arg('count_id'), sqlc.arg('tenant_id'), unnest(sqlc.arg('batch_ids')::uuid[]);

-- name: GetStockCountForUpdate :one
SELECT state, started_by_membership_id, started_at, submitted_by_membership_id, submitted_at,
       posted_by_membership_id, posted_at, cancelled_by_membership_id, cancelled_at, return_reason
FROM   inventory.stock_counts
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR    NO KEY UPDATE;

-- name: ListStockCountTallies :many
SELECT batch_id, system_qty, counted_qty, counted_by_membership_id
FROM   inventory.stock_count_lines
WHERE  tenant_id = sqlc.arg('tenant_id') AND count_id = sqlc.arg('count_id');

-- name: UpdateStockCount :exec
UPDATE inventory.stock_counts
SET    state = sqlc.arg('state'),
       submitted_by_membership_id = sqlc.arg('submitted_by_membership_id'), submitted_at = sqlc.arg('submitted_at'),
       posted_by_membership_id = sqlc.arg('posted_by_membership_id'), posted_at = sqlc.arg('posted_at'),
       cancelled_by_membership_id = sqlc.arg('cancelled_by_membership_id'), cancelled_at = sqlc.arg('cancelled_at'),
       return_reason = sqlc.arg('return_reason')
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: SetStockCountTally :exec
UPDATE inventory.stock_count_lines
SET    system_qty = sqlc.arg('system_qty')::bigint, counted_qty = sqlc.arg('counted_qty')::bigint,
       counted_by_membership_id = sqlc.arg('counted_by_membership_id')::uuid
WHERE  tenant_id = sqlc.arg('tenant_id') AND count_id = sqlc.arg('count_id') AND batch_id = sqlc.arg('batch_id');

-- name: GetStockCountView :one
SELECT c.id, c.state, c.started_by_membership_id, c.started_at, c.submitted_by_membership_id, c.submitted_at,
       c.posted_by_membership_id, c.posted_at, c.cancelled_by_membership_id, c.cancelled_at, c.return_reason, c.version,
       n.line_count, n.counted_count, n.difference_count,
       EXISTS (
           SELECT 1 FROM inventory.stock_movements m
           WHERE  m.tenant_id = c.tenant_id AND m.source_reference = 'stock_count:' || c.id::text AND m.correctable
           AND    NOT EXISTS (SELECT 1 FROM inventory.stock_movements x WHERE x.tenant_id = c.tenant_id AND x.reverses_movement_id = m.id)
           AND    NOT EXISTS (SELECT 1 FROM inventory.stock_change_requests x
                              WHERE x.tenant_id = c.tenant_id AND x.state = 'pending' AND x.reverses_movement_id = m.id)
       ) AS reversible
FROM   inventory.stock_counts c
CROSS  JOIN LATERAL (
       SELECT count(*) AS line_count, count(l.counted_qty) AS counted_count,
              count(*) FILTER (WHERE l.counted_qty <> l.system_qty) AS difference_count
       FROM   inventory.stock_count_lines l
       WHERE  l.tenant_id = c.tenant_id AND l.count_id = c.id) n
WHERE  c.tenant_id = sqlc.arg('tenant_id') AND c.id = sqlc.arg('id');

-- name: ListStockCountViews :many
-- Newest first. state '' = every state.
SELECT c.id, c.state, c.started_by_membership_id, c.started_at, c.submitted_by_membership_id, c.submitted_at,
       c.posted_by_membership_id, c.posted_at, c.cancelled_by_membership_id, c.cancelled_at, c.return_reason, c.version,
       n.line_count, n.counted_count, n.difference_count,
       EXISTS (
           SELECT 1 FROM inventory.stock_movements m
           WHERE  m.tenant_id = c.tenant_id AND m.source_reference = 'stock_count:' || c.id::text AND m.correctable
           AND    NOT EXISTS (SELECT 1 FROM inventory.stock_movements x WHERE x.tenant_id = c.tenant_id AND x.reverses_movement_id = m.id)
           AND    NOT EXISTS (SELECT 1 FROM inventory.stock_change_requests x
                              WHERE x.tenant_id = c.tenant_id AND x.state = 'pending' AND x.reverses_movement_id = m.id)
       ) AS reversible
FROM   inventory.stock_counts c
CROSS  JOIN LATERAL (
       SELECT count(*) AS line_count, count(l.counted_qty) AS counted_count,
              count(*) FILTER (WHERE l.counted_qty <> l.system_qty) AS difference_count
       FROM   inventory.stock_count_lines l
       WHERE  l.tenant_id = c.tenant_id AND l.count_id = c.id) n
WHERE  c.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('state')::text = '' OR c.state = sqlc.arg('state')::text)
AND    (c.started_at, c.id) < (sqlc.arg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY c.started_at DESC, c.id DESC
LIMIT  sqlc.arg('limit');

-- name: ListStockCountLineViews :many
SELECT l.batch_id, l.system_qty, l.counted_qty,
       b.batch_number, b.expiry_date, b.quantity_on_hand,
       p.id AS product_id, p.name AS product_name, p.sku
FROM   inventory.stock_count_lines l
JOIN   inventory.batches b ON b.id = l.batch_id AND b.tenant_id = l.tenant_id
JOIN   inventory.products p ON p.id = b.product_id AND p.tenant_id = l.tenant_id
WHERE  l.tenant_id = sqlc.arg('tenant_id') AND l.count_id = sqlc.arg('count_id')
ORDER  BY p.name, b.expiry_date, l.batch_id;
