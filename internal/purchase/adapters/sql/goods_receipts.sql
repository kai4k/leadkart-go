-- Purchase module — goods receipt (GRN) queries.

-- name: InsertGoodsReceipt :exec
INSERT INTO purchase.goods_receipts (
    id, tenant_id, number_seq, supplier_id, purchase_order_id, supplier_ref, received_on, billing, notes, lines,
    version, created_at, created_by_membership_id, status, failure_code, failure_line_no, failure_field,
    failure_field_code, failed_at, requested_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20);

-- name: GetGoodsReceiptByID :one
SELECT id, tenant_id, number_seq, supplier_id, purchase_order_id, supplier_ref, received_on, billing, notes, lines,
       version, created_at, created_by_membership_id, status, failure_code, failure_line_no, failure_field,
       failure_field_code, failed_at, requested_at,
       cancel_reason, cancel_requested_at, cancel_requested_by_membership_id, cancel_attempt_id, cancel_step,
       cancel_materials_out, cancel_failure_code, cancel_failure_batch_id, cancel_failure_batch_number,
       cancel_failure_short_qty, cancelled_at, released_bill_ids, supplier_ref_key
FROM   purchase.goods_receipts
WHERE  id = $1;

-- name: ListGoodsReceiptsByIDs :many
SELECT id, tenant_id, number_seq, supplier_id, purchase_order_id, supplier_ref, received_on, billing, notes, lines,
       version, created_at, created_by_membership_id, status, failure_code, failure_line_no, failure_field,
       failure_field_code, failed_at, requested_at,
       cancel_reason, cancel_requested_at, cancel_requested_by_membership_id, cancel_attempt_id, cancel_step,
       cancel_materials_out, cancel_failure_code, cancel_failure_batch_id, cancel_failure_batch_number,
       cancel_failure_short_qty, cancelled_at, released_bill_ids, supplier_ref_key
FROM   purchase.goods_receipts
WHERE  id = ANY(@ids::uuid[]);

-- name: GetGoodsReceiptByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, purchase_order_id, supplier_ref, received_on, billing, notes, lines,
       version, created_at, created_by_membership_id, status, failure_code, failure_line_no, failure_field,
       failure_field_code, failed_at, requested_at,
       cancel_reason, cancel_requested_at, cancel_requested_by_membership_id, cancel_attempt_id, cancel_step,
       cancel_materials_out, cancel_failure_code, cancel_failure_batch_id, cancel_failure_batch_number,
       cancel_failure_short_qty, cancelled_at, released_bill_ids, supplier_ref_key
FROM   purchase.goods_receipts
WHERE  id = $1
FOR UPDATE;

-- name: UpdateGoodsReceipt :exec
-- What moves after a receipt is posted: the billing progress, and the posting and cancellation sagas (status,
-- failure, the request time, the cancel_* attempt) with
-- the batches Inventory attached to the lines. The received facts of a receipt are never rewritten.
UPDATE purchase.goods_receipts SET billing = $2, lines = $3, version = $4, status = $5, failure_code = $6,
       failure_line_no = $7, failure_field = $8, failure_field_code = $9, failed_at = $10, requested_at = $11,
       cancel_reason = $12, cancel_requested_at = $13, cancel_requested_by_membership_id = $14, cancel_attempt_id = $15,
       cancel_step = $16, cancel_materials_out = $17, cancel_failure_code = $18, cancel_failure_batch_id = $19,
       cancel_failure_batch_number = $20, cancel_failure_short_qty = $21, cancelled_at = $22, released_bill_ids = $23
WHERE id = $1;

-- name: ListGoodsReceiptsPage :many
-- The receipt list of the company, newest first, keyset on (created_at, id) DESC: the page walks
-- idx_purchase_grn_tenant_created (lane PL). number_seq is the search by number (a key probe). One
-- supplier, or the suppliers a search named, read ListGoodsReceiptsPageOfSuppliers.
SELECT g.id, g.number_seq, g.supplier_id, s.name AS supplier_name, g.purchase_order_id, g.supplier_ref, g.received_on,
       g.billing, g.created_at, g.status, g.failure_code, g.failure_line_no, g.failure_field, g.failure_field_code,
       g.failed_at, g.requested_at
FROM   purchase.goods_receipts g
JOIN   purchase.suppliers s ON s.id = g.supplier_id
WHERE  g.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('status')::text IS NULL OR g.status = sqlc.narg('status')::text)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR g.number_seq = sqlc.narg('number_seq')::bigint)
AND    (sqlc.narg('date_from')::date IS NULL OR g.received_on >= sqlc.narg('date_from')::date)
AND    (sqlc.narg('date_to')::date IS NULL OR g.received_on <= sqlc.narg('date_to')::date)
AND    (g.created_at, g.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY g.created_at DESC, g.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListGoodsReceiptsPageOfSuppliers :many
-- shortcut: here the date range is a Filter on the supplier walk, bounded by those suppliers' history; index
-- (supplier_id, date) if one supplier's history makes it slow.
-- ListGoodsReceiptsPage of one supplier (the supplier filter) or of the suppliers a search named (at most
-- query.MaxSearchSuppliers): a recursive walk down each supplier's idx_purchase_grn_tenant_supplier_created,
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
             FROM   purchase.goods_receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.supplier_id
             AND    (sqlc.narg('status')::text IS NULL OR y.status = sqlc.narg('status')::text)
             AND    (sqlc.narg('date_from')::date IS NULL OR y.received_on >= sqlc.narg('date_from')::date)
             AND    (sqlc.narg('date_to')::date IS NULL OR y.received_on <= sqlc.narg('date_to')::date)
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.supplier_id, x.id, x.created_at, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.goods_receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.supplier_id
             AND    (sqlc.narg('status')::text IS NULL OR y.status = sqlc.narg('status')::text)
             AND    (sqlc.narg('date_from')::date IS NULL OR y.received_on >= sqlc.narg('date_from')::date)
             AND    (sqlc.narg('date_to')::date IS NULL OR y.received_on <= sqlc.narg('date_to')::date)
             AND    (y.created_at, y.id) < (w.created_at, w.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id, s.name AS supplier_name, t.purchase_order_id, t.supplier_ref, t.received_on,
       t.billing, t.created_at, t.status, t.failure_code, t.failure_line_no, t.failure_field, t.failure_field_code,
       t.failed_at, t.requested_at
FROM   (SELECT w.id, w.created_at FROM walk w ORDER BY w.created_at DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.goods_receipts t ON t.id = p.id
JOIN   purchase.suppliers s ON s.id = t.supplier_id
ORDER  BY p.created_at DESC, p.id DESC;

-- name: ListGoodsReceiptsToBillPage :many
-- The receipts a bill has not fully taken ("receipts pending for bill"), newest first, keyset on
-- (created_at, id) DESC. The literal status and billing predicate is the partial index's own (fix round 1c:
-- no Filter, so the walk never reads past a pending or failed receipt left unbilled): the list walks
-- idx_purchase_grn_received_to_bill to the page (lane PL), bounded by the open receipts, never by the history.
-- number_seq is the search by number (a key probe). One supplier, or the suppliers a search named, read
-- ListGoodsReceiptsToBillPageOfSuppliers.
SELECT g.id, g.number_seq, g.supplier_id, s.name AS supplier_name, g.purchase_order_id, g.supplier_ref, g.received_on,
       g.billing, g.created_at, g.status, g.failure_code, g.failure_line_no, g.failure_field, g.failure_field_code,
       g.failed_at, g.requested_at
FROM   purchase.goods_receipts g
JOIN   purchase.suppliers s ON s.id = g.supplier_id
WHERE  g.tenant_id = sqlc.arg('tenant_id')
AND    g.status = 'received'
AND    g.billing IN ('unbilled', 'part_billed')
AND    (sqlc.narg('number_seq')::bigint IS NULL OR g.number_seq = sqlc.narg('number_seq')::bigint)
AND    (sqlc.narg('date_from')::date IS NULL OR g.received_on >= sqlc.narg('date_from')::date)
AND    (sqlc.narg('date_to')::date IS NULL OR g.received_on <= sqlc.narg('date_to')::date)
AND    (g.created_at, g.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY g.created_at DESC, g.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListGoodsReceiptsToBillPageOfSuppliers :many
-- ListGoodsReceiptsToBillPage of one supplier (the supplier filter) or of the suppliers a search named (at most
-- query.MaxSearchSuppliers): a recursive walk down each supplier's idx_purchase_grn_supplier_received_to_bill
-- (its predicate is this list's whole filter, so a seek never reads past a pending or failed receipt: fix round 1b),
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
             FROM   purchase.goods_receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.supplier_id
             AND    y.status = 'received'
             AND    y.billing IN ('unbilled', 'part_billed')
             AND    (sqlc.narg('date_from')::date IS NULL OR y.received_on >= sqlc.narg('date_from')::date)
             AND    (sqlc.narg('date_to')::date IS NULL OR y.received_on <= sqlc.narg('date_to')::date)
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.supplier_id, x.id, x.created_at, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.goods_receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.supplier_id
             AND    y.status = 'received'
             AND    y.billing IN ('unbilled', 'part_billed')
             AND    (sqlc.narg('date_from')::date IS NULL OR y.received_on >= sqlc.narg('date_from')::date)
             AND    (sqlc.narg('date_to')::date IS NULL OR y.received_on <= sqlc.narg('date_to')::date)
             AND    (y.created_at, y.id) < (w.created_at, w.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id, s.name AS supplier_name, t.purchase_order_id, t.supplier_ref, t.received_on,
       t.billing, t.created_at, t.status, t.failure_code, t.failure_line_no, t.failure_field, t.failure_field_code,
       t.failed_at, t.requested_at
FROM   (SELECT w.id, w.created_at FROM walk w ORDER BY w.created_at DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.goods_receipts t ON t.id = p.id
JOIN   purchase.suppliers s ON s.id = t.supplier_id
ORDER  BY p.created_at DESC, p.id DESC;

-- name: InsertGoodsReceiptKey :exec
-- One delivered line of a receipt; the partial unique index uq_purchase_grn_keys_live (tenant, supplier, challan, line, live keys only) is the duplicate guard.
INSERT INTO purchase.goods_receipt_keys (tenant_id, supplier_id, ref_key, line_key, goods_receipt_id, number_seq, created_by_membership_id)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GoodsReceiptKeyBookedBy :one
-- Only a live key books a delivery: a failed or cancelled receipt released its keys (released_at).
-- The receipt that already booked one of the delivered lines of the supplier's challan (the live-key index range).
SELECT (coalesce(min(number_seq), 0))::bigint AS number_seq
FROM   purchase.goods_receipt_keys
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    supplier_id = sqlc.arg('supplier_id')
AND    ref_key = sqlc.arg('ref_key')
AND    released_at IS NULL
AND    line_key = ANY (sqlc.arg('line_keys')::text[]);

-- name: ReleaseGoodsReceiptKeys :exec
-- A failed or cancelled receipt releases the delivery it booked, so it can be posted again; the guard rows are kept.
UPDATE purchase.goods_receipt_keys SET released_at = $3
WHERE tenant_id = $1 AND goods_receipt_id = $2 AND released_at IS NULL;

-- name: ListReceivedGoodsReceiptsWithBatch :many
-- The supplier's receipts that took stock into an Inventory batch (idx_purchase_grn_lines_gin serves the
-- containment): a return draws on their lines. batch_ids holds batch_id and the batches re-batched into it;
-- receipts of batch_id itself come first, then the newest.
SELECT id, tenant_id, number_seq, supplier_id, purchase_order_id, supplier_ref, received_on, billing, notes, lines,
       version, created_at, created_by_membership_id, status, failure_code, failure_line_no, failure_field,
       failure_field_code, failed_at, requested_at,
       cancel_reason, cancel_requested_at, cancel_requested_by_membership_id, cancel_attempt_id, cancel_step,
       cancel_materials_out, cancel_failure_code, cancel_failure_batch_id, cancel_failure_batch_number,
       cancel_failure_short_qty, cancelled_at, released_bill_ids, supplier_ref_key
FROM   purchase.goods_receipts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status = 'received'
AND    supplier_id = sqlc.arg('supplier_id')
AND    lines @> ANY (ARRAY(SELECT jsonb_build_array(jsonb_build_object('batch_id', b)) FROM unnest(sqlc.arg('batch_ids')::text[]) AS b))
ORDER  BY lines @> jsonb_build_array(jsonb_build_object('batch_id', sqlc.arg('batch_id')::text)) DESC, created_at DESC, id DESC
LIMIT  1;

-- name: ListGoodsReceiptsOfOrder :many
SELECT id, number_seq, supplier_ref, received_on, billing, created_at, status, failure_code, failed_at, requested_at
FROM   purchase.goods_receipts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    purchase_order_id = sqlc.arg('purchase_order_id')
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: CountReceiptsReleasedOfBill :one
-- How many of a cancelled bill's receipts have taken their billed quantities back (each by primary key): the
-- release happens by event, one receipt at a time.
SELECT count(*)::bigint AS released
FROM   purchase.goods_receipts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id = ANY (sqlc.arg('receipt_ids')::uuid[])
AND    sqlc.arg('bill_id')::uuid = ANY (released_bill_ids);

-- name: SearchGoodsReceiptIDsByRef :many
-- The receipts the list's search names: the supplier's challan or invoice number (supplier_ref_key, its
-- validate.DocKey form) starts with ref_key, or number_seq is the receipt's own.
SELECT g.id
FROM   purchase.goods_receipts g
WHERE  g.tenant_id = sqlc.arg('tenant_id')
AND    g.supplier_ref_key >= sqlc.arg('ref_key')::text
AND    g.supplier_ref_key < sqlc.arg('ref_key')::text || chr(1114111)
UNION
SELECT g.id
FROM   purchase.goods_receipts g
WHERE  g.tenant_id = sqlc.arg('tenant_id')
AND    g.number_seq = sqlc.narg('number_seq')::bigint
LIMIT  sqlc.arg('row_limit');

-- name: ListGoodsReceiptsPageByIDs :many
-- ListGoodsReceiptsPage (to_bill: ListGoodsReceiptsToBillPage) of the receipts a search by the supplier's
-- number named (at most query.MaxSearchDocuments).
SELECT g.id, g.number_seq, g.supplier_id, s.name AS supplier_name, g.purchase_order_id, g.supplier_ref, g.received_on,
       g.billing, g.created_at, g.status, g.failure_code, g.failure_line_no, g.failure_field, g.failure_field_code,
       g.failed_at, g.requested_at
FROM   purchase.goods_receipts g
JOIN   purchase.suppliers s ON s.id = g.supplier_id
WHERE  g.tenant_id = sqlc.arg('tenant_id')
AND    g.id = ANY(sqlc.arg('ids')::uuid[])
AND    (NOT sqlc.arg('to_bill')::boolean OR (g.status = 'received' AND g.billing IN ('unbilled', 'part_billed')))
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR g.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.narg('status')::text IS NULL OR g.status = sqlc.narg('status')::text)
AND    (sqlc.narg('date_from')::date IS NULL OR g.received_on >= sqlc.narg('date_from')::date)
AND    (sqlc.narg('date_to')::date IS NULL OR g.received_on <= sqlc.narg('date_to')::date)
AND    (g.created_at, g.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY g.created_at DESC, g.id DESC
LIMIT  sqlc.arg('row_limit');
