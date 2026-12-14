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
-- The literal state predicate is the partial indexes' own: the list walks idx_purchase_po_awaiting_created,
-- and one supplier's list idx_purchase_po_supplier_awaiting, to the page (lane PL), bounded by the open
-- orders, never by the company's order history. The reader plans it with its values (readList), so the
-- optional filters fold away. number_seq is the search by number (a key probe); a search that names two or
-- more suppliers reads ListAwaitingOrdersPageOfSuppliers.
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.state, o.expected_on, o.total_paise, o.created_at
FROM   purchase.purchase_orders o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.state IN ('placed', 'part_received')
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR o.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR o.number_seq = sqlc.narg('number_seq')::bigint)
AND    (o.created_at, o.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY o.created_at DESC, o.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListAwaitingOrdersPageOfSuppliers :many
-- ListAwaitingOrdersPage for the suppliers a search named (two or more, at most query.MaxSearchSuppliers):
-- each supplier's open orders walk idx_purchase_po_supplier_awaiting to a page (a LATERAL with LIMIT), and
-- the page is the newest of those, one sort of at most (suppliers x page) rows: never the suppliers' whole
-- history, whatever the planner estimates of them (lane PL).
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.state, o.expected_on, o.total_paise, o.created_at
FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id) f
CROSS  JOIN LATERAL (
         SELECT x.id, x.number_seq, x.supplier_id, x.state, x.expected_on, x.total_paise, x.created_at
         FROM   purchase.purchase_orders x
         WHERE  x.tenant_id = sqlc.arg('tenant_id')
         AND    x.supplier_id = f.supplier_id
         AND    x.state IN ('placed', 'part_received')
         AND    (x.created_at, x.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
         ORDER  BY x.created_at DESC, x.id DESC
         LIMIT  sqlc.arg('row_limit')) o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
ORDER  BY o.created_at DESC, o.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListPurchaseOrdersPage :many
-- The order list, newest first, keyset on (created_at, id) DESC. state NULL = every state, else one state
-- (the views; the awaiting view reads ListAwaitingOrdersPage; one value, not an array: an index walks one
-- state in page order, never a set of them). supplier_id NULL = every supplier. number_seq
-- is the search by number (a key probe); a search that names two or more suppliers reads
-- ListPurchaseOrdersPageOfSuppliers. The reader plans it with its values (readList), so the optional filters
-- fold away and each filter walks its own index to the page (lane PL): the company
-- idx_purchase_po_tenant_created, a state idx_purchase_po_tenant_state_created, a supplier
-- idx_purchase_po_tenant_supplier_created, a supplier in a state idx_purchase_po_tenant_supplier_state_created.
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.state, o.expected_on, o.total_paise, o.created_at
FROM   purchase.purchase_orders o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('state')::text IS NULL OR o.state = sqlc.narg('state')::text)
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR o.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR o.number_seq = sqlc.narg('number_seq')::bigint)
AND    (o.created_at, o.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY o.created_at DESC, o.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListPurchaseOrdersPageOfSuppliers :many
-- ListPurchaseOrdersPage for the suppliers a search named (two or more, at most query.MaxSearchSuppliers):
-- each supplier's orders walk its index to a page (a LATERAL with LIMIT), and the page is the newest of
-- those, one sort of at most (suppliers x page) rows: never the suppliers' whole history (lane PL).
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.state, o.expected_on, o.total_paise, o.created_at
FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id) f
CROSS  JOIN LATERAL (
         SELECT x.id, x.number_seq, x.supplier_id, x.state, x.expected_on, x.total_paise, x.created_at
         FROM   purchase.purchase_orders x
         WHERE  x.tenant_id = sqlc.arg('tenant_id')
         AND    x.supplier_id = f.supplier_id
         AND    (sqlc.narg('state')::text IS NULL OR x.state = sqlc.narg('state')::text)
         AND    (x.created_at, x.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
         ORDER  BY x.created_at DESC, x.id DESC
         LIMIT  sqlc.arg('row_limit')) o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
ORDER  BY o.created_at DESC, o.id DESC
LIMIT  sqlc.arg('row_limit');
