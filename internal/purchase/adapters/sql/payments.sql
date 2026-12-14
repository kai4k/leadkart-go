-- Purchase module — supplier payments (append-only) and debit notes.

-- name: InsertSupplierPayment :exec
INSERT INTO purchase.supplier_payments (
    id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on, allocations,
    on_account_paise, created_at, created_by_membership_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

-- name: GetSupplierPaymentByID :one
SELECT id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on, allocations,
       on_account_paise, version, created_at, created_by_membership_id
FROM   purchase.supplier_payments
WHERE  id = $1;

-- name: GetSupplierPaymentByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on, allocations,
       on_account_paise, version, created_at, created_by_membership_id
FROM   purchase.supplier_payments
WHERE  id = $1
FOR UPDATE;

-- name: UpdateSupplierPaymentAllocations :exec
-- Only the allocations move: money held on account set against bills.
UPDATE purchase.supplier_payments SET allocations = $2, on_account_paise = $3, version = $4
WHERE id = $1;

-- name: ListSupplierPaymentsPage :many
-- The payment list of the company, newest first, keyset on (created_at, id) DESC. One supplier's payments
-- read ListSupplierPaymentsPageOfSuppliers.
SELECT p.id, p.number_seq, p.supplier_id, s.name AS supplier_name, p.amount_paise, p.method, p.reference, p.paid_on,
       p.on_account_paise, p.created_at
FROM   purchase.supplier_payments p
JOIN   purchase.suppliers s ON s.id = p.supplier_id
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    (p.created_at, p.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY p.created_at DESC, p.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListSupplierPaymentsPageOfSuppliers :many
-- ListSupplierPaymentsPage of one supplier (the supplier filter) or of the suppliers a search named (at most
-- query.MaxSearchSuppliers): a recursive walk down each supplier's idx_purchase_payments_tenant_supplier_created,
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
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.supplier_id
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.supplier_id, x.id, x.created_at, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.supplier_id
             AND    (y.created_at, y.id) < (w.created_at, w.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id, s.name AS supplier_name, t.amount_paise, t.method, t.reference, t.paid_on,
       t.on_account_paise, t.created_at
FROM   (SELECT w.id, w.created_at FROM walk w ORDER BY w.created_at DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.supplier_payments t ON t.id = p.id
JOIN   purchase.suppliers s ON s.id = t.supplier_id
ORDER  BY p.created_at DESC, p.id DESC;

-- name: CashPaidToSupplierOn :one
-- Cash already paid to one supplier on a date (Income Tax Act s.40A(3): above 10,000 rupees a day draws a warning).
SELECT (coalesce(sum(amount_paise), 0))::bigint AS cash_paise
FROM   purchase.supplier_payments
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    supplier_id = sqlc.arg('supplier_id')
AND    paid_on = sqlc.arg('paid_on')::date
AND    method = 'cash';

-- name: InsertDebitNote :exec
INSERT INTO purchase.debit_notes (
    id, tenant_id, number_seq, supplier_id, bill_id, reason, supplier_credit_ref, lines,
    taxable_paise, cgst_paise, sgst_paise, igst_paise, amount_paise, version, created_at, created_by_membership_id,
    status, failure_code, failure_batch_id, failed_at, requested_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21);

-- name: GetDebitNoteByID :one
SELECT id, tenant_id, number_seq, supplier_id, bill_id, reason, supplier_credit_ref, lines,
       taxable_paise, cgst_paise, sgst_paise, igst_paise, amount_paise, version, created_at, created_by_membership_id,
       status, failure_code, failure_batch_id, failed_at, requested_at
FROM   purchase.debit_notes
WHERE  id = $1;

-- name: GetDebitNoteByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, bill_id, reason, supplier_credit_ref, lines,
       taxable_paise, cgst_paise, sgst_paise, igst_paise, amount_paise, version, created_at, created_by_membership_id,
       status, failure_code, failure_batch_id, failed_at, requested_at
FROM   purchase.debit_notes
WHERE  id = $1
FOR UPDATE;

-- name: UpdateDebitNote :exec
-- What moves after a note is issued: the supplier's credit-note number, and the saga (status, failure, the request time).
UPDATE purchase.debit_notes SET supplier_credit_ref = $2, version = $3, status = $4, failure_code = $5, failure_batch_id = $6,
       failed_at = $7, requested_at = $8
WHERE id = $1;

-- name: ListDebitNotesPage :many
-- The debit-note list of the company, newest first, keyset on (created_at, id) DESC: the page walks
-- idx_purchase_dn_tenant_created (lane PL). number_seq is the search by number (a key probe). One supplier,
-- or the suppliers a search named, read ListDebitNotesPageOfSuppliers.
SELECT d.id, d.number_seq, d.supplier_id, s.name AS supplier_name, d.bill_id, d.reason, d.supplier_credit_ref,
       d.amount_paise, d.created_at, d.status, d.failure_code, d.failure_batch_id, d.failed_at, d.requested_at
FROM   purchase.debit_notes d
JOIN   purchase.suppliers s ON s.id = d.supplier_id
WHERE  d.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('number_seq')::bigint IS NULL OR d.number_seq = sqlc.narg('number_seq')::bigint)
AND    (d.created_at, d.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY d.created_at DESC, d.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListDebitNotesPageOfSuppliers :many
-- ListDebitNotesPage of one supplier (the supplier filter) or of the suppliers a search named (at most
-- query.MaxSearchSuppliers): a recursive walk down each supplier's idx_purchase_dn_tenant_supplier_created,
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
             FROM   purchase.debit_notes y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.supplier_id
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.supplier_id, x.id, x.created_at, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.debit_notes y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.supplier_id
             AND    (y.created_at, y.id) < (w.created_at, w.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id, s.name AS supplier_name, t.bill_id, t.reason, t.supplier_credit_ref,
       t.amount_paise, t.created_at, t.status, t.failure_code, t.failure_batch_id, t.failed_at, t.requested_at
FROM   (SELECT w.id, w.created_at FROM walk w ORDER BY w.created_at DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.debit_notes t ON t.id = p.id
JOIN   purchase.suppliers s ON s.id = t.supplier_id
ORDER  BY p.created_at DESC, p.id DESC;
