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
       failure_field_code, failed_at, requested_at
FROM   purchase.goods_receipts
WHERE  id = $1;

-- name: GetGoodsReceiptByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, purchase_order_id, supplier_ref, received_on, billing, notes, lines,
       version, created_at, created_by_membership_id, status, failure_code, failure_line_no, failure_field,
       failure_field_code, failed_at, requested_at
FROM   purchase.goods_receipts
WHERE  id = $1
FOR UPDATE;

-- name: UpdateGoodsReceipt :exec
-- What moves after a receipt is posted: the billing progress, and the saga (status, failure, the request time) with
-- the batches Inventory attached to the lines. The received facts of a receipt are never rewritten.
UPDATE purchase.goods_receipts SET billing = $2, lines = $3, version = $4, status = $5, failure_code = $6,
       failure_line_no = $7, failure_field = $8, failure_field_code = $9, failed_at = $10, requested_at = $11
WHERE id = $1;

-- name: ListGoodsReceiptsPage :many
-- The receipt list, newest first, keyset on (created_at, id) DESC. supplier_id NULL = every supplier.
-- number_seq is the search by number (a key probe); a search that names two or more suppliers reads
-- ListGoodsReceiptsPageOfSuppliers. The reader plans it with its values (readList), so the optional filters
-- fold away and the page walks idx_purchase_grn_tenant_created, or a supplier's
-- idx_purchase_grn_tenant_supplier_created, to the page (lane PL).
SELECT g.id, g.number_seq, g.supplier_id, s.name AS supplier_name, g.purchase_order_id, g.supplier_ref, g.received_on,
       g.billing, g.created_at, g.status, g.failure_code, g.failure_line_no, g.failure_field, g.failure_field_code,
       g.failed_at, g.requested_at
FROM   purchase.goods_receipts g
JOIN   purchase.suppliers s ON s.id = g.supplier_id
WHERE  g.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR g.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR g.number_seq = sqlc.narg('number_seq')::bigint)
AND    (g.created_at, g.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY g.created_at DESC, g.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListGoodsReceiptsPageOfSuppliers :many
-- ListGoodsReceiptsPage for the suppliers a search named (two or more, at most query.MaxSearchSuppliers):
-- each supplier's receipts walk idx_purchase_grn_tenant_supplier_created to a page (a LATERAL with LIMIT),
-- and the page is the newest of those, one sort of at most (suppliers x page) rows: never the suppliers'
-- whole history (lane PL).
SELECT g.id, g.number_seq, g.supplier_id, s.name AS supplier_name, g.purchase_order_id, g.supplier_ref, g.received_on,
       g.billing, g.created_at, g.status, g.failure_code, g.failure_line_no, g.failure_field, g.failure_field_code,
       g.failed_at, g.requested_at
FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id) f
CROSS  JOIN LATERAL (
         SELECT x.id, x.number_seq, x.supplier_id, x.purchase_order_id, x.supplier_ref, x.received_on,
                x.billing, x.created_at, x.status, x.failure_code, x.failure_line_no, x.failure_field, x.failure_field_code,
                x.failed_at, x.requested_at
         FROM   purchase.goods_receipts x
         WHERE  x.tenant_id = sqlc.arg('tenant_id')
         AND    x.supplier_id = f.supplier_id
         AND    (x.created_at, x.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
         ORDER  BY x.created_at DESC, x.id DESC
         LIMIT  sqlc.arg('row_limit')) g
JOIN   purchase.suppliers s ON s.id = g.supplier_id
ORDER  BY g.created_at DESC, g.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListGoodsReceiptsToBillPage :many
-- The receipts a bill has not fully taken ("receipts pending for bill"), newest first, keyset on
-- (created_at, id) DESC. The literal billing predicate is the partial indexes' own: the list walks
-- idx_purchase_grn_to_bill, and one supplier's list idx_purchase_grn_supplier_to_bill, to the page (lane PL),
-- bounded by the open receipts, never by the receipt history. The reader plans it with its values
-- (readList). number_seq is the search by number (a key probe); a search that names two or more suppliers
-- reads ListGoodsReceiptsToBillPageOfSuppliers.
SELECT g.id, g.number_seq, g.supplier_id, s.name AS supplier_name, g.purchase_order_id, g.supplier_ref, g.received_on,
       g.billing, g.created_at, g.status, g.failure_code, g.failure_line_no, g.failure_field, g.failure_field_code,
       g.failed_at, g.requested_at
FROM   purchase.goods_receipts g
JOIN   purchase.suppliers s ON s.id = g.supplier_id
WHERE  g.tenant_id = sqlc.arg('tenant_id')
AND    g.status = 'received'
AND    g.billing IN ('unbilled', 'part_billed')
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR g.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR g.number_seq = sqlc.narg('number_seq')::bigint)
AND    (g.created_at, g.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY g.created_at DESC, g.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListGoodsReceiptsToBillPageOfSuppliers :many
-- ListGoodsReceiptsToBillPage for the suppliers a search named (two or more, at most
-- query.MaxSearchSuppliers): each supplier's open receipts walk idx_purchase_grn_supplier_to_bill to a page
-- (a LATERAL with LIMIT), and the page is the newest of those, one sort of at most (suppliers x page) rows:
-- never the suppliers' whole history (lane PL).
SELECT g.id, g.number_seq, g.supplier_id, s.name AS supplier_name, g.purchase_order_id, g.supplier_ref, g.received_on,
       g.billing, g.created_at, g.status, g.failure_code, g.failure_line_no, g.failure_field, g.failure_field_code,
       g.failed_at, g.requested_at
FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id) f
CROSS  JOIN LATERAL (
         SELECT x.id, x.number_seq, x.supplier_id, x.purchase_order_id, x.supplier_ref, x.received_on,
                x.billing, x.created_at, x.status, x.failure_code, x.failure_line_no, x.failure_field, x.failure_field_code,
                x.failed_at, x.requested_at
         FROM   purchase.goods_receipts x
         WHERE  x.tenant_id = sqlc.arg('tenant_id')
         AND    x.supplier_id = f.supplier_id
         AND    x.status = 'received'
         AND    x.billing IN ('unbilled', 'part_billed')
         AND    (x.created_at, x.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
         ORDER  BY x.created_at DESC, x.id DESC
         LIMIT  sqlc.arg('row_limit')) g
JOIN   purchase.suppliers s ON s.id = g.supplier_id
ORDER  BY g.created_at DESC, g.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: InsertGoodsReceiptKey :exec
-- One delivered line of a receipt; the partial unique index uq_purchase_grn_keys_live (tenant, supplier, challan, line, live keys only) is the duplicate guard.
INSERT INTO purchase.goods_receipt_keys (tenant_id, supplier_id, ref_key, line_key, goods_receipt_id, number_seq, created_by_membership_id)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GoodsReceiptKeyBookedBy :one
-- Only a live key books a delivery: a failed receipt released its keys (released_at).
-- The receipt that already booked one of the delivered lines of the supplier's challan (the live-key index range).
SELECT (coalesce(min(number_seq), 0))::bigint AS number_seq
FROM   purchase.goods_receipt_keys
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    supplier_id = sqlc.arg('supplier_id')
AND    ref_key = sqlc.arg('ref_key')
AND    released_at IS NULL
AND    line_key = ANY (sqlc.arg('line_keys')::text[]);

-- name: ReleaseGoodsReceiptKeys :exec
-- A failed receipt releases the delivery it booked, so it can be posted again; the guard rows are kept.
UPDATE purchase.goods_receipt_keys SET released_at = $3
WHERE tenant_id = $1 AND goods_receipt_id = $2 AND released_at IS NULL;

-- name: LatestGoodsReceiptWithBatch :one
-- The supplier's latest receipt that took stock into an Inventory batch (idx_purchase_grn_lines_gin serves
-- the containment): a return is valued and taxed from that receipt line.
SELECT id, tenant_id, number_seq, supplier_id, purchase_order_id, supplier_ref, received_on, billing, notes, lines,
       version, created_at, created_by_membership_id, status, failure_code, failure_line_no, failure_field,
       failure_field_code, failed_at, requested_at
FROM   purchase.goods_receipts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status = 'received'
AND    supplier_id = sqlc.arg('supplier_id')
AND    lines @> jsonb_build_array(jsonb_build_object('batch_id', sqlc.arg('batch_id')::text))
ORDER  BY created_at DESC, id DESC
LIMIT  1;

-- name: ListGoodsReceiptsOfOrder :many
SELECT id, number_seq, supplier_ref, received_on, billing, created_at, status, failure_code, failed_at, requested_at
FROM   purchase.goods_receipts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    purchase_order_id = sqlc.arg('purchase_order_id')
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');
