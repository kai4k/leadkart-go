-- Purchase module — purchase-order queries. Lines are jsonb (written whole under the row lock).

-- name: InsertPurchaseOrder :exec
INSERT INTO purchase.purchase_orders (
    id, tenant_id, number_seq, supplier_id, state, expected_on, notes, reason, lines, total_paise,
    version, created_at, updated_at, created_by
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14);

-- name: GetPurchaseOrderByID :one
SELECT id, tenant_id, number_seq, supplier_id, state, expected_on, notes, reason, lines, total_paise,
       version, created_at, updated_at, created_by
FROM   purchase.purchase_orders
WHERE  id = $1;

-- name: GetPurchaseOrderByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, state, expected_on, notes, reason, lines, total_paise,
       version, created_at, updated_at, created_by
FROM   purchase.purchase_orders
WHERE  id = $1
FOR UPDATE;

-- name: UpdatePurchaseOrder :exec
UPDATE purchase.purchase_orders SET
    supplier_id = $2, state = $3, expected_on = $4, notes = $5, reason = $6, lines = $7, total_paise = $8,
    version = $9, updated_at = $10
WHERE id = $1;

-- name: ListPurchaseOrdersPage :many
-- The order list, newest first, keyset on (created_at, id) DESC. states empty = every state; the
-- "awaiting receipt" view passes placed + part_received. supplier_id NULL = every supplier. The two
-- optional filters stay catch-all terms: the plan test runs the shipped text under both plan modes.
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.state, o.expected_on, o.total_paise, o.created_at
FROM   purchase.purchase_orders o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR o.state = ANY(sqlc.arg('states')::text[]))
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR o.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (o.created_at, o.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY o.created_at DESC, o.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: OpenOrdersForSupplierProducts :many
-- Open order lines of a supplier that still expect goods: the pick list of a receipt without typing.
SELECT id, number_seq, expected_on, lines
FROM   purchase.purchase_orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    supplier_id = sqlc.arg('supplier_id')
AND    state IN ('placed', 'part_received')
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');
