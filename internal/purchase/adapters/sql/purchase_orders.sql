-- Purchase module — purchase-order queries. Lines are jsonb (written whole under the row lock).

-- name: InsertPurchaseOrder :exec
INSERT INTO purchase.purchase_orders (
    id, tenant_id, number_seq, supplier_id, state, expected_on, notes, reason, lines, total_paise,
    version, created_at, updated_at, created_by_membership_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14);

-- name: GetPurchaseOrderByID :one
SELECT id, tenant_id, number_seq, supplier_id, state, expected_on, notes, reason, lines, total_paise,
       version, created_at, updated_at, created_by_membership_id
FROM   purchase.purchase_orders
WHERE  id = $1;

-- name: GetPurchaseOrderByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, state, expected_on, notes, reason, lines, total_paise,
       version, created_at, updated_at, created_by_membership_id
FROM   purchase.purchase_orders
WHERE  id = $1
FOR UPDATE;

-- name: UpdatePurchaseOrder :exec
UPDATE purchase.purchase_orders SET
    supplier_id = $2, state = $3, expected_on = $4, notes = $5, reason = $6, lines = $7, total_paise = $8,
    version = $9, updated_at = $10
WHERE id = $1;

-- name: ListAwaitingOrdersPage :many
-- The orders awaiting goods (placed or part received), newest first, keyset on (created_at, id) DESC.
-- The literal state predicate is the partial index's own (idx_purchase_po_awaiting_created): the list is
-- bounded by the open orders, never by the company's order history.
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.state, o.expected_on, o.total_paise, o.created_at
FROM   purchase.purchase_orders o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.state IN ('placed', 'part_received')
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR o.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (NOT sqlc.arg('restrict_suppliers')::boolean OR o.supplier_id = ANY(sqlc.arg('supplier_ids')::uuid[]))
AND    (sqlc.narg('number_seq')::bigint IS NULL OR o.number_seq = sqlc.narg('number_seq')::bigint)
AND    (o.created_at, o.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY o.created_at DESC, o.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListPurchaseOrdersPage :many
-- The order list, newest first, keyset on (created_at, id) DESC. states empty = every state; the
-- "awaiting receipt" view passes placed + part_received. supplier_id NULL = every supplier. The two
-- optional filters stay catch-all terms: the plan test runs the shipped text under both plan modes.
-- The search (`q`): restrict_suppliers narrows to the suppliers whose name starts with it
-- (SearchSupplierIDsByName), number_seq to the one document it names; both off = no search.
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.state, o.expected_on, o.total_paise, o.created_at
FROM   purchase.purchase_orders o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR o.state = ANY(sqlc.arg('states')::text[]))
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR o.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (NOT sqlc.arg('restrict_suppliers')::boolean OR o.supplier_id = ANY(sqlc.arg('supplier_ids')::uuid[]))
AND    (sqlc.narg('number_seq')::bigint IS NULL OR o.number_seq = sqlc.narg('number_seq')::bigint)
AND    (o.created_at, o.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY o.created_at DESC, o.id DESC
LIMIT  sqlc.arg('row_limit');
