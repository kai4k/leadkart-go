-- Purchase module — purchase-bill queries and the payables reads. The bill row IS the payables
-- projection: paid, debited and outstanding move under the bill's row lock in the same transaction as
-- every payment and debit note (never a second table that could disagree).

-- name: InsertBill :exec
INSERT INTO purchase.bills (
    id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review,
    itc_eligible, supplier_state, company_state, lines, taxable_paise, cgst_paise, sgst_paise, igst_paise,
    round_off_paise, total_paise, paid_paise, debited_paise, outstanding_paise, version, created_at, updated_at, created_by_membership_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
    $11, $12, $13, $14, $15, $16, $17, $18,
    $19, $20, $21, $22, $23, $24, $25, $26, $27
);

-- name: GetBillByID :one
SELECT id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review,
       itc_eligible, supplier_state, company_state, lines, taxable_paise, cgst_paise, sgst_paise, igst_paise,
       round_off_paise, total_paise, paid_paise, debited_paise, outstanding_paise,
       variance_accepted_by_membership_id, variance_accepted_at, version, created_at, updated_at, created_by_membership_id
FROM   purchase.bills
WHERE  id = $1;

-- name: BillInvoiceExists :one
-- Is the supplier's invoice already entered in the fiscal year? Served by the unique key
-- (tenant_id, invoice_key, fiscal_year, supplier_id); the insert's own unique violation is the final guard.
SELECT EXISTS (
    SELECT 1
    FROM   purchase.bills
    WHERE  tenant_id = sqlc.arg('tenant_id')
    AND    supplier_id = sqlc.arg('supplier_id')
    AND    invoice_key = sqlc.arg('invoice_key')
    AND    fiscal_year = sqlc.arg('fiscal_year')
) AS entered;

-- name: GetBillByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review,
       itc_eligible, supplier_state, company_state, lines, taxable_paise, cgst_paise, sgst_paise, igst_paise,
       round_off_paise, total_paise, paid_paise, debited_paise, outstanding_paise,
       variance_accepted_by_membership_id, variance_accepted_at, version, created_at, updated_at, created_by_membership_id
FROM   purchase.bills
WHERE  id = $1
FOR UPDATE;

-- name: UpdateBillState :exec
-- What moves after a bill is entered: the review flag (and who released it) and the settlement columns.
UPDATE purchase.bills SET review = $2, paid_paise = $3, debited_paise = $4, outstanding_paise = $5, version = $6, updated_at = $7,
       variance_accepted_by_membership_id = $8, variance_accepted_at = $9
WHERE id = $1;

-- name: ListBillsPage :many
-- The bill list, newest first, keyset on (created_at, id) DESC. supplier_id NULL = every supplier.
-- number_seq is the search by number (a key probe); a search that names two or more suppliers reads
-- ListBillsPageOfSuppliers. The reader plans it with its values (readList), so the optional filters fold
-- away and the page walks idx_purchase_bills_tenant_created, or a supplier's
-- idx_purchase_bills_tenant_supplier_created, to the page (lane PL).
SELECT b.id, b.number_seq, b.supplier_id, s.name AS supplier_name, b.invoice_no, b.bill_date, b.due_on, b.review,
       b.total_paise, b.outstanding_paise, b.created_at
FROM   purchase.bills b
JOIN   purchase.suppliers s ON s.id = b.supplier_id
WHERE  b.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR b.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR b.number_seq = sqlc.narg('number_seq')::bigint)
AND    (b.created_at, b.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY b.created_at DESC, b.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListBillsPageOfSuppliers :many
-- ListBillsPage for the suppliers a search named (two or more, at most query.MaxSearchSuppliers): each
-- supplier's bills walk idx_purchase_bills_tenant_supplier_created to a page (a LATERAL with LIMIT), and the
-- page is the newest of those, one sort of at most (suppliers x page) rows: never the suppliers' whole
-- history, whatever the planner estimates of them (lane PL).
SELECT b.id, b.number_seq, b.supplier_id, s.name AS supplier_name, b.invoice_no, b.bill_date, b.due_on, b.review,
       b.total_paise, b.outstanding_paise, b.created_at
FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id) f
CROSS  JOIN LATERAL (
         SELECT x.id, x.number_seq, x.supplier_id, x.invoice_no, x.bill_date, x.due_on, x.review,
                x.total_paise, x.outstanding_paise, x.created_at
         FROM   purchase.bills x
         WHERE  x.tenant_id = sqlc.arg('tenant_id')
         AND    x.supplier_id = f.supplier_id
         AND    (x.created_at, x.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
         ORDER  BY x.created_at DESC, x.id DESC
         LIMIT  sqlc.arg('row_limit')) b
JOIN   purchase.suppliers s ON s.id = b.supplier_id
ORDER  BY b.created_at DESC, b.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListPayablesPage :many
-- What is owed, by due date then id (keyset): the open bills and the open opening payables, what the
-- company owed at the cut-over (migration 20261210040002), each arm walking its own index to the page (its
-- own ORDER BY and LIMIT) and the two pages merged in due-date order. The reader plans it with its values
-- (readList), so each filter folds into its own index (lane PL): the company idx_purchase_bills_payables and
-- idx_purchase_opening_payables_payables; a supplier idx_purchase_bills_supplier_payables and
-- idx_purchase_opening_payables_supplier_payables; the opening bills without a number
-- idx_purchase_opening_payables_unnumbered. kind is `bill` or `opening_bill`; an opening has no LeadKart
-- number (0) and carries the old books' bill number as its invoice_no; an advance paid (outstanding below
-- zero) is never listed. min_days_past_due / max_days_past_due bound an ageing bucket by days past due at
-- today (negative = not yet due), written as a due-date range of the index (due_on <= today - min, due_on >=
-- today - max) so a bucket reads its own dates, never every open payable; a bucket of NULL bounds is open on
-- that side. supplier_id NULL = every supplier. missing_bill_number narrows to the opening bills imported
-- without a number (?missing=bill_number, lane OA round 1): no LeadKart bill misses its number, so the bills
-- arm reads nothing.
SELECT p.kind, p.id, p.number_seq, p.supplier_id, s.name AS supplier_name, p.invoice_no, p.bill_date, p.due_on, p.review,
       p.total_paise, p.outstanding_paise,
       (sqlc.arg('today')::date - p.due_on)::integer AS days_past_due
FROM (
    (SELECT 'bill'::text AS kind, b.id, b.number_seq, b.supplier_id, b.invoice_no, b.bill_date, b.due_on, b.review,
           b.total_paise, b.outstanding_paise
    FROM   purchase.bills b
    WHERE  b.tenant_id = sqlc.arg('tenant_id')
    AND    b.outstanding_paise > 0
    AND    NOT sqlc.arg('missing_bill_number')::boolean
    AND    (sqlc.narg('supplier_id')::uuid IS NULL OR b.supplier_id = sqlc.narg('supplier_id')::uuid)
    AND    (sqlc.narg('min_days_past_due')::integer IS NULL OR b.due_on <= sqlc.arg('today')::date - sqlc.narg('min_days_past_due')::integer)
    AND    (sqlc.narg('max_days_past_due')::integer IS NULL OR b.due_on >= sqlc.arg('today')::date - sqlc.narg('max_days_past_due')::integer)
    AND    (b.due_on, b.id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid)
    ORDER  BY b.due_on, b.id
    LIMIT  sqlc.arg('row_limit'))
    UNION ALL
    (SELECT 'opening_bill'::text, o.id, 0::bigint, o.supplier_id, o.number, o.bill_date, o.due_on, 'ok'::text,
           COALESCE(o.bill_amount_paise, o.open_paise), o.outstanding_paise
    FROM   purchase.opening_payables o
    WHERE  o.tenant_id = sqlc.arg('tenant_id')
    AND    o.outstanding_paise > 0
    AND    (NOT sqlc.arg('missing_bill_number')::boolean OR (o.kind = 'bill' AND o.number = ''))
    AND    (sqlc.narg('supplier_id')::uuid IS NULL OR o.supplier_id = sqlc.narg('supplier_id')::uuid)
    AND    (sqlc.narg('min_days_past_due')::integer IS NULL OR o.due_on <= sqlc.arg('today')::date - sqlc.narg('min_days_past_due')::integer)
    AND    (sqlc.narg('max_days_past_due')::integer IS NULL OR o.due_on >= sqlc.arg('today')::date - sqlc.narg('max_days_past_due')::integer)
    AND    (o.due_on, o.id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid)
    ORDER  BY o.due_on, o.id
    LIMIT  sqlc.arg('row_limit'))
) p
JOIN   purchase.suppliers s ON s.id = p.supplier_id
ORDER  BY p.due_on, p.id
LIMIT  sqlc.arg('row_limit');

-- name: PayablesAgeing :one
-- The whole company's payables by days past due at today: not yet due, 1-15, 16-30, 31-60, over 60. The open
-- bills and the open opening payables (migration 20261210040002) alike; an advance paid is never aged.
SELECT (count(*) FILTER (WHERE b.due_on >= sqlc.arg('today')::date))::bigint AS not_due_count,
       (coalesce(sum(b.outstanding_paise) FILTER (WHERE b.due_on >= sqlc.arg('today')::date), 0))::bigint AS not_due_paise,
       (coalesce(sum(b.outstanding_paise) FILTER (WHERE sqlc.arg('today')::date - b.due_on BETWEEN 1 AND 15), 0))::bigint AS d1_15_paise,
       (count(*) FILTER (WHERE sqlc.arg('today')::date - b.due_on BETWEEN 1 AND 15))::bigint AS d1_15_count,
       (coalesce(sum(b.outstanding_paise) FILTER (WHERE sqlc.arg('today')::date - b.due_on BETWEEN 16 AND 30), 0))::bigint AS d16_30_paise,
       (count(*) FILTER (WHERE sqlc.arg('today')::date - b.due_on BETWEEN 16 AND 30))::bigint AS d16_30_count,
       (coalesce(sum(b.outstanding_paise) FILTER (WHERE sqlc.arg('today')::date - b.due_on BETWEEN 31 AND 60), 0))::bigint AS d31_60_paise,
       (count(*) FILTER (WHERE sqlc.arg('today')::date - b.due_on BETWEEN 31 AND 60))::bigint AS d31_60_count,
       (coalesce(sum(b.outstanding_paise) FILTER (WHERE sqlc.arg('today')::date - b.due_on > 60), 0))::bigint AS over_60_paise,
       (count(*) FILTER (WHERE sqlc.arg('today')::date - b.due_on > 60))::bigint AS over_60_count,
       (coalesce(sum(b.outstanding_paise) FILTER (WHERE b.due_on BETWEEN sqlc.arg('today')::date AND sqlc.arg('soon')::date), 0))::bigint AS due_soon_paise,
       (count(*) FILTER (WHERE b.due_on BETWEEN sqlc.arg('today')::date AND sqlc.arg('soon')::date))::bigint AS due_soon_count
FROM   (SELECT bb.due_on, bb.outstanding_paise FROM purchase.bills bb
        WHERE  bb.tenant_id = sqlc.arg('tenant_id') AND bb.outstanding_paise > 0
        UNION ALL
        SELECT o.due_on, o.outstanding_paise FROM purchase.opening_payables o
        WHERE  o.tenant_id = sqlc.arg('tenant_id') AND o.outstanding_paise > 0) b;

-- name: InsertBillReceipts :exec
-- The receipts a bill covers, written in the bill's transaction in one statement (migration
-- 20261130080004; GOR-M10): one row per distinct receipt id.
INSERT INTO purchase.bill_receipts (tenant_id, goods_receipt_id, bill_id, created_at, created_by_membership_id)
SELECT sqlc.arg('tenant_id'), grn, sqlc.arg('bill_id'), sqlc.arg('created_at'), sqlc.arg('created_by_membership_id')
FROM   unnest(sqlc.arg('grn_ids')::uuid[]) AS grn
ON CONFLICT DO NOTHING;

-- name: BillsOfReceipt :many
-- The bills that cover a receipt, for the receipt's detail: the receipt's links by primary key
-- (tenant, receipt), each bill by its own. The three-way match itself reads nothing here: the receipt row
-- carries its billed quantities and the bill handler locks it.
SELECT b.id, b.number_seq, b.invoice_no, b.total_paise, b.outstanding_paise
FROM   purchase.bill_receipts br
JOIN   purchase.bills b ON b.id = br.bill_id
WHERE  br.tenant_id = sqlc.arg('tenant_id')
AND    br.goods_receipt_id = sqlc.arg('grn_id')::uuid
ORDER  BY b.created_at DESC, b.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: SupplierStatement :many
-- One supplier's ledger: bills (credit), payments and debit notes (debit), and the opening payables of the
-- cut-over (`opening_bill`, migration 20261210040002: what was owed is a credit, an advance paid a debit;
-- `opening_on_account`, an on-account payment of the old books, migration 20261214210001: a debit;
-- doc_number is the old books' bill or voucher number, empty for the other documents), newest first, keyset
-- on (created_at, id) DESC. Each of the four documents walks its (tenant, supplier, created_at) index to a
-- page below the cursor (its own ORDER BY and LIMIT), and the page is the newest of those four pages: a page
-- reads at most four pages of the supplier's documents, never the supplier's whole ledger (lane PL).
SELECT kind, doc_id, number_seq, doc_number, doc_date, debit_paise, credit_paise, created_at FROM (
    (SELECT 'bill'::text AS kind, b.id AS doc_id, b.number_seq, ''::text AS doc_number, b.bill_date AS doc_date,
           0::bigint AS debit_paise, b.total_paise AS credit_paise, b.created_at
    FROM   purchase.bills b
    WHERE  b.tenant_id = sqlc.arg('tenant_id') AND b.supplier_id = sqlc.arg('supplier_id')
    AND    (b.created_at, b.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
    ORDER  BY b.created_at DESC, b.id DESC
    LIMIT  sqlc.arg('row_limit'))
    UNION ALL
    (SELECT 'payment'::text, p.id, p.number_seq, ''::text, p.paid_on, p.amount_paise, 0::bigint, p.created_at
    FROM   purchase.supplier_payments p
    WHERE  p.tenant_id = sqlc.arg('tenant_id') AND p.supplier_id = sqlc.arg('supplier_id')
    AND    (p.created_at, p.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
    ORDER  BY p.created_at DESC, p.id DESC
    LIMIT  sqlc.arg('row_limit'))
    UNION ALL
    -- a debit note is dated on the business day it was issued (IST, the market default), not the UTC day
    (SELECT 'debit_note'::text, d.id, d.number_seq, ''::text, (d.created_at AT TIME ZONE 'Asia/Kolkata')::date, d.amount_paise, 0::bigint, d.created_at
    FROM   purchase.debit_notes d
    WHERE  d.tenant_id = sqlc.arg('tenant_id') AND d.supplier_id = sqlc.arg('supplier_id')
    AND    (d.status = 'issued' OR (d.status = 'pending' AND d.bill_id IS NOT NULL))
    AND    (d.created_at, d.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
    ORDER  BY d.created_at DESC, d.id DESC
    LIMIT  sqlc.arg('row_limit'))
    UNION ALL
    (SELECT CASE WHEN o.kind = 'on_account' THEN 'opening_on_account' ELSE 'opening_bill' END::text, o.id, 0::bigint, o.number, o.bill_date,
           GREATEST(-o.open_paise, 0)::bigint, GREATEST(o.open_paise, 0)::bigint, o.created_at
    FROM   purchase.opening_payables o
    WHERE  o.tenant_id = sqlc.arg('tenant_id') AND o.supplier_id = sqlc.arg('supplier_id')
    AND    (o.created_at, o.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
    ORDER  BY o.created_at DESC, o.id DESC
    LIMIT  sqlc.arg('row_limit'))
) AS ledger
ORDER  BY created_at DESC, doc_id DESC
LIMIT  sqlc.arg('row_limit');

-- name: SupplierBalance :one
-- What the company owes one supplier: the outstanding amount of its bills and of its open opening payables
-- (migration 20261210040002), and what stands to the company's credit: the advances paid on account, the
-- opening advances (an opening payable below zero) and the debit notes that lowered no bill (the statement
-- lists them all, so the two always agree). The credit is purchase.supplier_on_account_paise (migration
-- 20261214210004), the one definition the due-bill alert reads too.
SELECT (coalesce((SELECT sum(b.outstanding_paise) FROM purchase.bills b
                  WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.supplier_id = sqlc.arg('supplier_id')), 0)
        + coalesce((SELECT sum(o.outstanding_paise) FROM purchase.opening_payables o
                  WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.supplier_id = sqlc.arg('supplier_id') AND o.outstanding_paise > 0), 0))::bigint AS outstanding_paise,
       purchase.supplier_on_account_paise(sqlc.arg('tenant_id'), sqlc.arg('supplier_id'))::bigint AS on_account_paise;
