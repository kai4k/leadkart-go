-- Purchase module — supplier payments (append-only) and debit notes.

-- name: InsertSupplierPayment :exec
INSERT INTO purchase.supplier_payments (
    id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on,
    on_account_paise, created_at, created_by_membership_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: GetSupplierPaymentByID :one
SELECT id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on,
       on_account_paise, version, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id,
       cancelled_by_operator_person_id
FROM   purchase.supplier_payments
WHERE  id = $1;

-- name: GetSupplierPaymentByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on,
       on_account_paise, version, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id,
       cancelled_by_operator_person_id
FROM   purchase.supplier_payments
WHERE  id = $1
FOR UPDATE;

-- name: UpdateSupplierPayment :exec
-- What moves on a payment: the money held on account (set against bills as credit is applied, given back as an
-- application is reversed) and its cancellation (when, why, and by whom: a member or the operator person; all NULL or
-- empty while it stands).
UPDATE purchase.supplier_payments SET on_account_paise = $2, version = $3, cancelled_at = $4, cancel_reason = $5,
       cancelled_by_membership_id = $6, cancelled_by_operator_person_id = $7
WHERE id = $1;

-- name: ListSupplierPaymentsPage :many
-- The payment list, newest first, keyset on (created_at, id) DESC. supplier_id NULL = every supplier. A cancelled payment
-- stays listed with its cancelled_at (kept with its number, its money no longer counted).
SELECT p.id, p.number_seq, p.supplier_id, s.name AS supplier_name, p.amount_paise, p.method, p.reference, p.paid_on,
       p.on_account_paise, p.created_at, p.cancelled_at
FROM   purchase.supplier_payments p
JOIN   purchase.suppliers s ON s.id = p.supplier_id
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR p.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (p.created_at, p.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY p.created_at DESC, p.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: CashPaidToSupplierOn :one
-- Cash already paid to one supplier on a date (Income Tax Act s.40A(3): above 10,000 rupees a day draws a warning); a cancelled payment's cash does not count.
SELECT (coalesce(sum(amount_paise), 0))::bigint AS cash_paise
FROM   purchase.supplier_payments
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    supplier_id = sqlc.arg('supplier_id')
AND    paid_on = sqlc.arg('paid_on')::date
AND    method = 'cash'
AND    cancelled_at IS NULL;

-- name: ListSupplierCredits :many
-- What stands to the company's credit with one supplier, one row per credit still to apply (apply-credit spec
-- 2026-12-14): its payments' money on account (not cancelled), its opening payables below zero, its issued debit notes
-- that name no bill with credit not yet applied. The same three sets purchase.supplier_on_account_paise sums, each
-- read through its partial index (idx_purchase_payments_supplier_on_account, idx_purchase_opening_payables_supplier_credit,
-- idx_purchase_dn_supplier_unapplied): the live credits only, never the supplier's history. A payment is dated paid_on,
-- an opening payable bill_date; a note by its business day, which the caller reads from created_at (doc_on NULL). In no
-- order: the caller sorts the live set.
SELECT 'payment'::text AS source_kind, p.id AS source_id, p.number_seq, ''::text AS number, p.paid_on AS doc_on, p.created_at,
       p.on_account_paise AS available_paise
FROM   purchase.supplier_payments p
WHERE  p.tenant_id = sqlc.arg('tenant_id') AND p.supplier_id = sqlc.arg('supplier_id') AND p.on_account_paise > 0 AND p.cancelled_at IS NULL
UNION ALL
SELECT 'opening', o.id, 0, o.number, o.bill_date, o.created_at, -o.outstanding_paise
FROM   purchase.opening_payables o
WHERE  o.tenant_id = sqlc.arg('tenant_id') AND o.supplier_id = sqlc.arg('supplier_id') AND o.outstanding_paise < 0
UNION ALL
SELECT 'debit_note', d.id, d.number_seq, '', NULL, d.created_at, d.unapplied_paise
FROM   purchase.debit_notes d
WHERE  d.tenant_id = sqlc.arg('tenant_id') AND d.supplier_id = sqlc.arg('supplier_id') AND d.unapplied_paise > 0;

-- name: InsertDebitNote :exec
INSERT INTO purchase.debit_notes (
    id, tenant_id, number_seq, supplier_id, bill_id, reason, supplier_credit_ref, lines,
    taxable_paise, cgst_paise, sgst_paise, igst_paise, amount_paise, version, created_at, created_by_membership_id,
    status, failure_code, failure_batch_id, failed_at, requested_at, unapplied_paise
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22);

-- name: GetDebitNoteByID :one
SELECT id, tenant_id, number_seq, supplier_id, bill_id, reason, supplier_credit_ref, lines,
       taxable_paise, cgst_paise, sgst_paise, igst_paise, amount_paise, version, created_at, created_by_membership_id,
       status, failure_code, failure_batch_id, failed_at, requested_at, unapplied_paise
FROM   purchase.debit_notes
WHERE  id = $1;

-- name: GetDebitNoteByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, bill_id, reason, supplier_credit_ref, lines,
       taxable_paise, cgst_paise, sgst_paise, igst_paise, amount_paise, version, created_at, created_by_membership_id,
       status, failure_code, failure_batch_id, failed_at, requested_at, unapplied_paise
FROM   purchase.debit_notes
WHERE  id = $1
FOR UPDATE;

-- name: UpdateDebitNote :exec
-- What moves after a note is issued: the supplier's credit-note number, the saga (status, failure, the request time)
-- and the credit a bill-less issued note still holds to apply (unapplied_paise).
UPDATE purchase.debit_notes SET supplier_credit_ref = $2, version = $3, status = $4, failure_code = $5, failure_batch_id = $6,
       failed_at = $7, requested_at = $8, unapplied_paise = $9
WHERE id = $1;

-- name: ListDebitNotesPage :many
-- The debit-note list, newest first, keyset on (created_at, id) DESC. supplier_id NULL = every supplier.
SELECT d.id, d.number_seq, d.supplier_id, s.name AS supplier_name, d.bill_id, d.reason, d.supplier_credit_ref,
       d.amount_paise, d.created_at, d.status, d.failure_code, d.failure_batch_id, d.failed_at, d.requested_at
FROM   purchase.debit_notes d
JOIN   purchase.suppliers s ON s.id = d.supplier_id
WHERE  d.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR d.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (NOT sqlc.arg('restrict_suppliers')::boolean OR d.supplier_id = ANY(sqlc.arg('supplier_ids')::uuid[]))
AND    (sqlc.narg('number_seq')::bigint IS NULL OR d.number_seq = sqlc.narg('number_seq')::bigint)
AND    (d.created_at, d.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY d.created_at DESC, d.id DESC
LIMIT  sqlc.arg('row_limit');
