-- Write-off, adjustment and re-batch requests. Every statement names the tenant on top of RLS.

-- name: InsertStockChange :execrows
-- No row when a reversal of the movement already waits; DO NOTHING keeps the caller's transaction alive.
INSERT INTO inventory.stock_change_requests (
    id, tenant_id, batch_id, type, direction, quantity, reason, state,
    requested_by_membership_id, requested_at, target_batch_id, reverses_movement_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
ON CONFLICT (tenant_id, reverses_movement_id) WHERE state = 'pending' DO NOTHING;

-- name: GetStockChangeForUpdate :one
SELECT batch_id, type, direction, quantity, reason, state, requested_by_membership_id,
       requested_at, decision_reason, target_batch_id, reverses_movement_id
FROM   inventory.stock_change_requests
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR    NO KEY UPDATE;

-- name: DecideStockChange :exec
UPDATE inventory.stock_change_requests
SET    state = sqlc.arg('state'), decided_by_membership_id = sqlc.arg('decided_by_membership_id'),
       decided_at = sqlc.arg('decided_at'), decision_reason = sqlc.arg('decision_reason'),
       movement_id = sqlc.arg('movement_id')
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetStockChangeView :one
SELECT r.id, r.state, r.type, r.direction, r.quantity, r.reason,
       r.requested_by_membership_id, r.requested_at, r.decided_by_membership_id, r.decided_at, r.decision_reason, r.version, r.movement_id,
       b.id AS batch_id, b.batch_number, b.expiry_date, b.purchase_price_paise,
       p.id AS product_id, p.name AS product_name, p.sku,
       t.id AS target_batch_id, t.batch_number AS target_batch_number, t.expiry_date AS target_expiry_date,
       o.id AS original_id, o.type AS original_type, o.quantity AS original_quantity, o.occurred_at AS original_occurred_at,
       (m.id IS NOT NULL
        AND NOT EXISTS (SELECT 1 FROM inventory.stock_movements x WHERE x.tenant_id = r.tenant_id AND x.reverses_movement_id = m.id)
        AND NOT EXISTS (SELECT 1 FROM inventory.stock_change_requests x
                        WHERE x.tenant_id = r.tenant_id AND x.state = 'pending' AND x.reverses_movement_id = m.id))::boolean AS reversible
FROM   inventory.stock_change_requests r
JOIN   inventory.batches b ON b.id = r.batch_id AND b.tenant_id = r.tenant_id
JOIN   inventory.products p ON p.id = b.product_id AND p.tenant_id = r.tenant_id
LEFT   JOIN inventory.batches t ON t.id = r.target_batch_id AND t.tenant_id = r.tenant_id
LEFT   JOIN inventory.stock_movements o ON o.id = r.reverses_movement_id AND o.tenant_id = r.tenant_id
LEFT   JOIN inventory.stock_movements m ON m.id = r.movement_id AND m.tenant_id = r.tenant_id AND m.correctable
WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = sqlc.arg('id');

-- name: ListStockChangeQueue :many
-- Pending requests another member made, oldest first.
SELECT r.id, r.state, r.type, r.direction, r.quantity, r.reason,
       r.requested_by_membership_id, r.requested_at, r.decided_by_membership_id, r.decided_at, r.decision_reason, r.version, r.movement_id,
       b.id AS batch_id, b.batch_number, b.expiry_date, b.purchase_price_paise,
       p.id AS product_id, p.name AS product_name, p.sku,
       t.id AS target_batch_id, t.batch_number AS target_batch_number, t.expiry_date AS target_expiry_date,
       o.id AS original_id, o.type AS original_type, o.quantity AS original_quantity, o.occurred_at AS original_occurred_at,
       (m.id IS NOT NULL
        AND NOT EXISTS (SELECT 1 FROM inventory.stock_movements x WHERE x.tenant_id = r.tenant_id AND x.reverses_movement_id = m.id)
        AND NOT EXISTS (SELECT 1 FROM inventory.stock_change_requests x
                        WHERE x.tenant_id = r.tenant_id AND x.state = 'pending' AND x.reverses_movement_id = m.id))::boolean AS reversible
FROM   inventory.stock_change_requests r
JOIN   inventory.batches b ON b.id = r.batch_id AND b.tenant_id = r.tenant_id
JOIN   inventory.products p ON p.id = b.product_id AND p.tenant_id = r.tenant_id
LEFT   JOIN inventory.batches t ON t.id = r.target_batch_id AND t.tenant_id = r.tenant_id
LEFT   JOIN inventory.stock_movements o ON o.id = r.reverses_movement_id AND o.tenant_id = r.tenant_id
LEFT   JOIN inventory.stock_movements m ON m.id = r.movement_id AND m.tenant_id = r.tenant_id AND m.correctable
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.state = 'pending'
AND    r.requested_by_membership_id <> sqlc.arg('caller')
AND    (r.requested_at, r.id) > (sqlc.arg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY r.requested_at, r.id
LIMIT  sqlc.arg('limit');

-- name: ListMyStockChanges :many
-- The caller's own requests, newest first. state '' = every state.
SELECT r.id, r.state, r.type, r.direction, r.quantity, r.reason,
       r.requested_by_membership_id, r.requested_at, r.decided_by_membership_id, r.decided_at, r.decision_reason, r.version, r.movement_id,
       b.id AS batch_id, b.batch_number, b.expiry_date, b.purchase_price_paise,
       p.id AS product_id, p.name AS product_name, p.sku,
       t.id AS target_batch_id, t.batch_number AS target_batch_number, t.expiry_date AS target_expiry_date,
       o.id AS original_id, o.type AS original_type, o.quantity AS original_quantity, o.occurred_at AS original_occurred_at,
       (m.id IS NOT NULL
        AND NOT EXISTS (SELECT 1 FROM inventory.stock_movements x WHERE x.tenant_id = r.tenant_id AND x.reverses_movement_id = m.id)
        AND NOT EXISTS (SELECT 1 FROM inventory.stock_change_requests x
                        WHERE x.tenant_id = r.tenant_id AND x.state = 'pending' AND x.reverses_movement_id = m.id))::boolean AS reversible
FROM   inventory.stock_change_requests r
JOIN   inventory.batches b ON b.id = r.batch_id AND b.tenant_id = r.tenant_id
JOIN   inventory.products p ON p.id = b.product_id AND p.tenant_id = r.tenant_id
LEFT   JOIN inventory.batches t ON t.id = r.target_batch_id AND t.tenant_id = r.tenant_id
LEFT   JOIN inventory.stock_movements o ON o.id = r.reverses_movement_id AND o.tenant_id = r.tenant_id
LEFT   JOIN inventory.stock_movements m ON m.id = r.movement_id AND m.tenant_id = r.tenant_id AND m.correctable
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.requested_by_membership_id = sqlc.arg('caller')
AND    (sqlc.arg('state')::text = '' OR r.state = sqlc.arg('state')::text)
AND    (r.requested_at, r.id) < (sqlc.arg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY r.requested_at DESC, r.id DESC
LIMIT  sqlc.arg('limit');

-- name: ListRebatchSources :many
-- Every batch whose units were re-batched into the batch, directly or through another, latest first.
-- UNION drops repeats, so a move and its move back terminate.
WITH RECURSIVE sources(id, decided_at) AS (
    SELECT r.batch_id, r.decided_at
    FROM   inventory.stock_change_requests r
    WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.state = 'approved' AND r.target_batch_id = sqlc.arg('batch_id')::uuid
    AND    NOT EXISTS (SELECT 1 FROM inventory.stock_movements x WHERE x.tenant_id = r.tenant_id AND x.reverses_movement_id = r.movement_id)
    UNION
    SELECT r.batch_id, r.decided_at
    FROM   inventory.stock_change_requests r
    JOIN   sources s ON r.target_batch_id = s.id
    WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.state = 'approved'
    AND    NOT EXISTS (SELECT 1 FROM inventory.stock_movements x WHERE x.tenant_id = r.tenant_id AND x.reverses_movement_id = r.movement_id)
)
SELECT id FROM sources GROUP BY id ORDER BY max(decided_at) DESC, id;
