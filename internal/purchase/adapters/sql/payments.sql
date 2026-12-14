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
-- The payment list, newest first, keyset on (created_at, id) DESC. supplier_id NULL = every supplier.
SELECT p.id, p.number_seq, p.supplier_id, s.name AS supplier_name, p.amount_paise, p.method, p.reference, p.paid_on,
       p.on_account_paise, p.created_at
FROM   purchase.supplier_payments p
JOIN   purchase.suppliers s ON s.id = p.supplier_id
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR p.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (p.created_at, p.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY p.created_at DESC, p.id DESC
LIMIT  sqlc.arg('row_limit');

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
-- The debit-note list, newest first, keyset on (created_at, id) DESC. supplier_id NULL = every supplier.
-- number_seq is the search by number (a key probe); a search that names two or more suppliers reads
-- ListDebitNotesPageOfSuppliers. The reader plans it with its values (readList), so the optional filters
-- fold away and the page walks idx_purchase_dn_tenant_created, or a supplier's
-- idx_purchase_dn_tenant_supplier_created, to the page (lane PL).
SELECT d.id, d.number_seq, d.supplier_id, s.name AS supplier_name, d.bill_id, d.reason, d.supplier_credit_ref,
       d.amount_paise, d.created_at, d.status, d.failure_code, d.failure_batch_id, d.failed_at, d.requested_at
FROM   purchase.debit_notes d
JOIN   purchase.suppliers s ON s.id = d.supplier_id
WHERE  d.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR d.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR d.number_seq = sqlc.narg('number_seq')::bigint)
AND    (d.created_at, d.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY d.created_at DESC, d.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListDebitNotesPageOfSuppliers :many
-- ListDebitNotesPage for the suppliers a search named (two or more, at most query.MaxSearchSuppliers): each
-- supplier's debit notes walk idx_purchase_dn_tenant_supplier_created to a page (a LATERAL with LIMIT), and
-- the page is the newest of those, one sort of at most (suppliers x page) rows: never the suppliers' whole
-- history (lane PL).
SELECT d.id, d.number_seq, d.supplier_id, s.name AS supplier_name, d.bill_id, d.reason, d.supplier_credit_ref,
       d.amount_paise, d.created_at, d.status, d.failure_code, d.failure_batch_id, d.failed_at, d.requested_at
FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id) f
CROSS  JOIN LATERAL (
         SELECT x.id, x.number_seq, x.supplier_id, x.bill_id, x.reason, x.supplier_credit_ref,
                x.amount_paise, x.created_at, x.status, x.failure_code, x.failure_batch_id, x.failed_at, x.requested_at
         FROM   purchase.debit_notes x
         WHERE  x.tenant_id = sqlc.arg('tenant_id')
         AND    x.supplier_id = f.supplier_id
         AND    (x.created_at, x.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
         ORDER  BY x.created_at DESC, x.id DESC
         LIMIT  sqlc.arg('row_limit')) d
JOIN   purchase.suppliers s ON s.id = d.supplier_id
ORDER  BY d.created_at DESC, d.id DESC
LIMIT  sqlc.arg('row_limit');
