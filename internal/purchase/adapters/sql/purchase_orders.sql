-- Purchase module — purchase-order queries. Lines are jsonb (written whole under the row lock).

-- name: InsertPurchaseOrder :exec
INSERT INTO purchase.purchase_orders (
    id, tenant_id, number_seq, supplier_id, state, expected_on, notes, reason, lines, total_paise,
    version, created_at, updated_at, created_by_membership_id, seller, supplier
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16);

-- name: GetPurchaseOrderByID :one
SELECT id, tenant_id, number_seq, supplier_id, state, expected_on, notes, reason, lines, total_paise,
       version, created_at, updated_at, created_by_membership_id, seller, supplier
FROM   purchase.purchase_orders
WHERE  id = $1;

-- name: GetPurchaseOrderByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, state, expected_on, notes, reason, lines, total_paise,
       version, created_at, updated_at, created_by_membership_id, seller, supplier
FROM   purchase.purchase_orders
WHERE  id = $1
FOR UPDATE;

-- name: UpdatePurchaseOrder :exec
UPDATE purchase.purchase_orders SET
    supplier_id = $2, state = $3, expected_on = $4, notes = $5, reason = $6, lines = $7, total_paise = $8,
    version = $9, updated_at = $10, seller = $11, supplier = $12
WHERE id = $1;

-- name: ListAwaitingOrdersPage :many
-- The orders awaiting goods (placed or part received), newest first, keyset on (created_at, id) DESC.
-- The literal state predicate is the partial index's own: the list walks idx_purchase_po_awaiting_created to
-- the page (lane PL), bounded by the open orders, never by the company's order history. number_seq is the
-- search by number (a key probe). One supplier, or the suppliers a search named, read
-- ListAwaitingOrdersPageOfSuppliers.
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.state, o.expected_on, o.total_paise, o.created_at
FROM   purchase.purchase_orders o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.state IN ('placed', 'part_received')
AND    (sqlc.narg('number_seq')::bigint IS NULL OR o.number_seq = sqlc.narg('number_seq')::bigint)
AND    (sqlc.narg('created_from')::timestamptz IS NULL OR o.created_at >= sqlc.narg('created_from')::timestamptz)
AND    (sqlc.narg('created_before')::timestamptz IS NULL OR o.created_at < sqlc.narg('created_before')::timestamptz)
AND    (o.created_at, o.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY o.created_at DESC, o.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListAwaitingOrdersPageOfSuppliers :many
-- ListAwaitingOrdersPage of one supplier (the supplier filter) or of the suppliers a search named (at most
-- query.MaxSearchSuppliers): a recursive walk down each supplier's idx_purchase_po_supplier_awaiting,
-- every step a LIMIT 1 seek after the previous row (the first after the cursor), at most a page of steps a
-- supplier; the page is the newest of the walked keys (one sort of at most suppliers x page keys), then read
-- by its keys. Why this shape (lane PL fix round 1, C-1): the planner prices one supplier's rows at its table
-- frequency times the company's share, a few tens for a supplier with pages of them, and then reads them all
-- and sorts them.
-- A LIMIT 1 seek walks: every seek binds the supplier and its bound as parameters of a LATERAL (the
-- cursor behind OFFSET 0), so every supplier shares one parameterised plan, priced at the average
-- supplier's per-seek estimate. That plan is gated at the seed's estimate (1 row a seek) and at a denser
-- seed's (3 to 6 rows, fix round 1d); a higher estimate favours the walk (the LIMIT discounts it).
-- A page never reads the supplier's history.
WITH RECURSIVE walk AS (
    SELECT x.supplier_id AS supplier_id, x.id, x.created_at, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_created_at')::timestamptz AS created_at, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.purchase_orders y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.supplier_id
             AND    y.state IN ('placed', 'part_received')
             AND    (sqlc.narg('created_from')::timestamptz IS NULL OR y.created_at >= sqlc.narg('created_from')::timestamptz)
             AND    (sqlc.narg('created_before')::timestamptz IS NULL OR y.created_at < sqlc.narg('created_before')::timestamptz)
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.supplier_id, x.id, x.created_at, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.purchase_orders y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.supplier_id
             AND    y.state IN ('placed', 'part_received')
             AND    (sqlc.narg('created_from')::timestamptz IS NULL OR y.created_at >= sqlc.narg('created_from')::timestamptz)
             AND    (sqlc.narg('created_before')::timestamptz IS NULL OR y.created_at < sqlc.narg('created_before')::timestamptz)
             AND    (y.created_at, y.id) < (w.created_at, w.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id, s.name AS supplier_name, t.state, t.expected_on, t.total_paise, t.created_at
FROM   (SELECT w.id, w.created_at FROM walk w ORDER BY w.created_at DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.purchase_orders t ON t.id = p.id
JOIN   purchase.suppliers s ON s.id = t.supplier_id
ORDER  BY p.created_at DESC, p.id DESC;

-- name: ListPurchaseOrdersPage :many
-- The order list of the company, newest first, keyset on (created_at, id) DESC. state NULL = every state,
-- else one state (the views; the awaiting view reads ListAwaitingOrdersPage; one value, not an array: an
-- index walks one state in page order, never a set of them). The reader plans it with its values (readList),
-- so the optional filters fold away and each walks its own index to the page (lane PL): the company
-- idx_purchase_po_tenant_created, a state idx_purchase_po_tenant_state_created. number_seq is the search by
-- number (a key probe). One supplier, or the suppliers a search named, read ListPurchaseOrdersPageOfSuppliers.
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.state, o.expected_on, o.total_paise, o.created_at
FROM   purchase.purchase_orders o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('state')::text IS NULL OR o.state = sqlc.narg('state')::text)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR o.number_seq = sqlc.narg('number_seq')::bigint)
AND    (sqlc.narg('created_from')::timestamptz IS NULL OR o.created_at >= sqlc.narg('created_from')::timestamptz)
AND    (sqlc.narg('created_before')::timestamptz IS NULL OR o.created_at < sqlc.narg('created_before')::timestamptz)
AND    (o.created_at, o.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY o.created_at DESC, o.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListPurchaseOrdersPageOfSuppliers :many
-- shortcut: here the date range is a Filter on the supplier walk, bounded by those suppliers' history; index
-- (supplier_id, date) if one supplier's history makes it slow.
-- ListPurchaseOrdersPage of one supplier (the supplier filter) or of the suppliers a search named (at most
-- query.MaxSearchSuppliers): a recursive walk down each supplier's idx_purchase_po_tenant_supplier_created (in a state:
-- idx_purchase_po_tenant_supplier_state_created),
-- every step a LIMIT 1 seek after the previous row (the first after the cursor), at most a page of steps a
-- supplier; the page is the newest of the walked keys (one sort of at most suppliers x page keys), then read
-- by its keys. Why this shape (lane PL fix round 1, C-1): the planner prices one supplier's rows at its table
-- frequency times the company's share, a few tens for a supplier with pages of them, and then reads them all
-- and sorts them.
-- A LIMIT 1 seek walks: every seek binds the supplier and its bound as parameters of a LATERAL (the
-- cursor behind OFFSET 0), so every supplier shares one parameterised plan, priced at the average
-- supplier's per-seek estimate. That plan is gated at the seed's estimate (1 row a seek) and at a denser
-- seed's (3 to 6 rows, fix round 1d); a higher estimate favours the walk (the LIMIT discounts it).
-- A page never reads the supplier's history.
WITH RECURSIVE walk AS (
    SELECT x.supplier_id AS supplier_id, x.id, x.created_at, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_created_at')::timestamptz AS created_at, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.purchase_orders y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.supplier_id
             AND    (sqlc.narg('state')::text IS NULL OR y.state = sqlc.narg('state')::text)
             AND    (sqlc.narg('created_from')::timestamptz IS NULL OR y.created_at >= sqlc.narg('created_from')::timestamptz)
             AND    (sqlc.narg('created_before')::timestamptz IS NULL OR y.created_at < sqlc.narg('created_before')::timestamptz)
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.supplier_id, x.id, x.created_at, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.purchase_orders y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.supplier_id
             AND    (sqlc.narg('state')::text IS NULL OR y.state = sqlc.narg('state')::text)
             AND    (sqlc.narg('created_from')::timestamptz IS NULL OR y.created_at >= sqlc.narg('created_from')::timestamptz)
             AND    (sqlc.narg('created_before')::timestamptz IS NULL OR y.created_at < sqlc.narg('created_before')::timestamptz)
             AND    (y.created_at, y.id) < (w.created_at, w.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id, s.name AS supplier_name, t.state, t.expected_on, t.total_paise, t.created_at
FROM   (SELECT w.id, w.created_at FROM walk w ORDER BY w.created_at DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.purchase_orders t ON t.id = p.id
JOIN   purchase.suppliers s ON s.id = t.supplier_id
ORDER  BY p.created_at DESC, p.id DESC;
