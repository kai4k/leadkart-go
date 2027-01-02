-- Purchase module — packing material and its append-only ledger.

-- name: InsertMaterial :exec
INSERT INTO purchase.materials (
    id, tenant_id, name, name_key, unit, hsn, gst_rate_bps, reorder_level, quantity_on_hand,
    is_active, version, created_at, updated_at, created_by_membership_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14);

-- name: GetMaterialByID :one
SELECT id, tenant_id, name, name_key, unit, hsn, gst_rate_bps, reorder_level, quantity_on_hand,
       is_active, version, created_at, updated_at, created_by_membership_id
FROM   purchase.materials
WHERE  id = $1;

-- name: GetMaterialByIDForUpdate :one
SELECT id, tenant_id, name, name_key, unit, hsn, gst_rate_bps, reorder_level, quantity_on_hand,
       is_active, version, created_at, updated_at, created_by_membership_id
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
    id, tenant_id, material_id, kind, quantity, on_hand_after, reference, occurred_at, created_by_membership_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: ListMaterialsPage :many
-- The material list, newest first, keyset on (created_at, id) DESC (ADR 0038). active_filter '' = all,
-- 'active' or 'inactive'.
SELECT id, name, unit, hsn, gst_rate_bps, reorder_level, quantity_on_hand, is_active, created_at
FROM   purchase.materials
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.arg('active_filter')::text = '' OR is_active = (sqlc.arg('active_filter')::text = 'active'))
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListMaterialOptions :many
-- The pickers: materials whose name starts with the typed text (every one when empty), active ones first.
SELECT id, name, unit, hsn, gst_rate_bps, quantity_on_hand, is_active
FROM   purchase.materials
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  starts_with(name_key, sqlc.arg('name_prefix')::text)
ORDER  BY is_active DESC, name_key, id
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

-- name: LockMaterials :exec
-- A transaction-scoped advisory lock on the company's packing-material stock, held to the end of the transaction, in
-- its own key namespace ('purchase.materials:').
SELECT pg_advisory_xact_lock(hashtextextended('purchase.materials:' || sqlc.arg('tenant_id')::uuid::text, 0));

-- name: MaterialLockHeld :one
-- Whether THIS transaction holds the company's packing-material lock (LockMaterials' key): a granted advisory lock of
-- this backend whose 64-bit key (classid high, objid low, objsubid 1) is the same hash.
SELECT EXISTS (
    SELECT 1
    FROM   pg_catalog.pg_locks l
    WHERE  l.locktype = 'advisory'
    AND    l.pid      = pg_backend_pid()
    AND    l.database = (SELECT d.oid FROM pg_catalog.pg_database d WHERE d.datname = current_database())
    AND    l.granted
    AND    l.objsubid = 1
    AND    ((l.classid::bigint << 32) | l.objid::bigint)
           = hashtextextended('purchase.materials:' || sqlc.arg('tenant_id')::uuid::text, 0)
)::boolean AS held;
