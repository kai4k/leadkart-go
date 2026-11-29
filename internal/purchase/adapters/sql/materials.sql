-- Purchase module — packing material and its append-only ledger.

-- name: InsertMaterial :exec
INSERT INTO purchase.materials (
    id, tenant_id, name, name_key, unit, hsn, gst_rate_bps, reorder_level, quantity_on_hand,
    is_active, version, created_at, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13);

-- name: GetMaterialByID :one
SELECT id, tenant_id, name, name_key, unit, hsn, gst_rate_bps, reorder_level, quantity_on_hand,
       is_active, version, created_at, updated_at
FROM   purchase.materials
WHERE  id = $1;

-- name: GetMaterialByIDForUpdate :one
SELECT id, tenant_id, name, name_key, unit, hsn, gst_rate_bps, reorder_level, quantity_on_hand,
       is_active, version, created_at, updated_at
FROM   purchase.materials
WHERE  id = $1
FOR UPDATE;

-- name: UpdateMaterial :exec
UPDATE purchase.materials SET
    name = $2, name_key = $3, unit = $4, hsn = $5, gst_rate_bps = $6, reorder_level = $7,
    quantity_on_hand = $8, is_active = $9, version = $10, updated_at = $11
WHERE id = $1;

-- name: InsertMaterialMovement :exec
INSERT INTO purchase.material_movements (
    id, tenant_id, material_id, kind, quantity, on_hand_after, reference, occurred_at, actor_membership_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: ListMaterialsPage :many
-- The material list by name, keyset on (name_key, id) ASC. cursor_name '' = the first page.
SELECT id, name, unit, hsn, gst_rate_bps, reorder_level, quantity_on_hand, is_active, name_key
FROM   purchase.materials
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('active_filter')::text = '' OR is_active = (sqlc.arg('active_filter')::text = 'active'))
AND    (name_key, id) > (sqlc.arg('cursor_name')::text, sqlc.arg('cursor_id')::uuid)
ORDER  BY name_key, id
LIMIT  sqlc.arg('row_limit');

-- name: ListMaterialMovementsPage :many
-- One material's ledger, newest first, keyset on (occurred_at, id) DESC.
SELECT id, kind, quantity, on_hand_after, reference, occurred_at
FROM   purchase.material_movements
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    material_id = sqlc.arg('material_id')
AND    (occurred_at, id) < (sqlc.arg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY occurred_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: MaterialNames :many
SELECT id, name
FROM   purchase.materials
WHERE  id = ANY(sqlc.arg('ids')::uuid[]);
