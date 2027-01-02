-- Purchase module — purchase-bill queries and the payables reads. The bill row IS the payables
-- projection: paid, debited and outstanding move under the supplier's money lock (supplier_money.sql) and the
-- bill's row lock, in the same transaction as every payment and debit note (never a second table that could disagree).

-- name: InsertBill :exec
INSERT INTO purchase.bills (
    id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review,
    itc_eligible, supplier_state, company_state, lines, taxable_paise, cgst_paise, sgst_paise, igst_paise,
    round_off_paise, total_paise, paid_paise, debited_paise, outstanding_paise, version, created_at, updated_at, created_by_membership_id,
    charges, discount_paise, charges_taxable_paise, charges_exempt_paise, tcs_paise, supplier
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
    $11, $12, $13, $14, $15, $16, $17, $18,
    $19, $20, $21, $22, $23, $24, $25, $26, $27,
    $28, $29, $30, $31, $32, $33
);

-- name: GetBillByID :one
SELECT id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review,
       itc_eligible, supplier_state, company_state, lines, taxable_paise, cgst_paise, sgst_paise, igst_paise,
       round_off_paise, total_paise, paid_paise, debited_paise, outstanding_paise,
       variance_accepted_by_membership_id, variance_accepted_at, version, created_at, updated_at, created_by_membership_id,
       status, cancel_reason, cancelled_at, cancelled_by_membership_id,
       charges, discount_paise, charges_taxable_paise, charges_exempt_paise, tcs_paise, supplier, revised_by_membership_ids
FROM   purchase.bills
WHERE  id = $1 AND tenant_id = $2;

-- name: ListBilledInvoices :many
-- Which of the suppliers' invoices with one of the keys have a live bill. Served by the unique key
-- (tenant_id, invoice_key, fiscal_year, supplier_id) over live bills.
SELECT supplier_id, invoice_key, fiscal_year
FROM   purchase.bills
WHERE  tenant_id   = sqlc.arg('tenant_id')
AND    invoice_key = ANY(sqlc.arg('invoice_keys')::text[])
AND    supplier_id = ANY(sqlc.arg('supplier_ids')::uuid[])
AND    status      = 'live';

-- name: BillInvoiceExists :one
-- Is the supplier's invoice already entered in the fiscal year? Served by the unique key
-- (tenant_id, invoice_key, fiscal_year, supplier_id) over live bills (a cancelled bill frees its invoice); the insert's own unique violation is the final guard.
SELECT EXISTS (
    SELECT 1
    FROM   purchase.bills
    WHERE  tenant_id = sqlc.arg('tenant_id')
    AND    supplier_id = sqlc.arg('supplier_id')
    AND    invoice_key = sqlc.arg('invoice_key')
    AND    fiscal_year = sqlc.arg('fiscal_year')
    AND    status = 'live'
) AS entered;

-- name: ListLiveBillsByReceipts :many
-- The supplier's live bills that bill a line of one of the receipts: what a debit note may debit.
SELECT id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review,
       itc_eligible, supplier_state, company_state, lines, taxable_paise, cgst_paise, sgst_paise, igst_paise,
       round_off_paise, total_paise, paid_paise, debited_paise, outstanding_paise,
       variance_accepted_by_membership_id, variance_accepted_at, version, created_at, updated_at, created_by_membership_id,
       status, cancel_reason, cancelled_at, cancelled_by_membership_id,
       charges, discount_paise, charges_taxable_paise, charges_exempt_paise, tcs_paise, supplier, revised_by_membership_ids
FROM   purchase.bills
WHERE  tenant_id = sqlc.arg('tenant_id') AND supplier_id = sqlc.arg('supplier_id') AND status <> 'cancelled'
AND    lines @> ANY (ARRAY(SELECT jsonb_build_array(jsonb_build_object('grn_id', g)) FROM unnest(sqlc.arg('grn_ids')::text[]) AS g))
ORDER  BY created_at, id;

-- name: GetBillByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review,
       itc_eligible, supplier_state, company_state, lines, taxable_paise, cgst_paise, sgst_paise, igst_paise,
       round_off_paise, total_paise, paid_paise, debited_paise, outstanding_paise,
       variance_accepted_by_membership_id, variance_accepted_at, version, created_at, updated_at, created_by_membership_id,
       status, cancel_reason, cancelled_at, cancelled_by_membership_id,
       charges, discount_paise, charges_taxable_paise, charges_exempt_paise, tcs_paise, supplier, revised_by_membership_ids
FROM   purchase.bills
WHERE  id = $1 AND tenant_id = $2
FOR UPDATE;

-- name: UpdateBillState :exec
-- What moves after a bill is entered: the review flag (and who released it) and the settlement columns.
UPDATE purchase.bills SET review = $2, paid_paise = $3, debited_paise = $4, outstanding_paise = $5, version = $6, updated_at = $7,
       variance_accepted_by_membership_id = $8, variance_accepted_at = $9, status = $10, cancel_reason = $11,
       cancelled_at = $12, cancelled_by_membership_id = $13
WHERE id = $1 AND tenant_id = $14;

-- name: ReviseBill :exec
-- A held bill entered again: what was typed and what is computed from it. The total and what is owed move together
-- (bills_check), so this runs before UpdateBillState, which writes the rest.
UPDATE purchase.bills SET invoice_no = $2, invoice_key = $3, fiscal_year = $4, bill_date = $5, due_on = $6, itc_eligible = $7,
       supplier_state = $8, company_state = $9, lines = $10, taxable_paise = $11, cgst_paise = $12, sgst_paise = $13, igst_paise = $14,
       round_off_paise = $15, total_paise = $16, outstanding_paise = $16 - paid_paise - debited_paise, charges = $17, discount_paise = $18, charges_taxable_paise = $19,
       charges_exempt_paise = $20, tcs_paise = $21, supplier = $22, revised_by_membership_ids = $23
WHERE id = $1 AND tenant_id = $24;

-- name: ListBillsPage :many
-- The bill list of the company, newest first, keyset on (created_at, id) DESC: the page walks
-- idx_purchase_bills_tenant_created (lane PL). number_seq is the search by number (a key probe). One
-- supplier, or the suppliers a search named, read ListBillsPageOfSuppliers.
SELECT b.id, b.number_seq, b.supplier_id, s.name AS supplier_name, b.invoice_no, b.bill_date, b.due_on, b.review,
       b.total_paise, b.outstanding_paise, b.created_at, b.status
FROM   purchase.bills b
JOIN   purchase.suppliers s ON s.id = b.supplier_id
WHERE  b.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('status')::text IS NULL OR b.status = sqlc.narg('status')::text)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR b.number_seq = sqlc.narg('number_seq')::bigint)
AND    (sqlc.narg('bill_from')::date IS NULL OR b.bill_date >= sqlc.narg('bill_from')::date)
AND    (sqlc.narg('bill_to')::date IS NULL OR b.bill_date <= sqlc.narg('bill_to')::date)
AND    (b.created_at, b.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY b.created_at DESC, b.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListBillsPageOfSuppliers :many
-- shortcut: here the date range is a Filter on the supplier walk, bounded by those suppliers' history; index
-- (supplier_id, date) if one supplier's history makes it slow.
-- ListBillsPage of one supplier (the supplier filter) or of the suppliers a search named (at most
-- query.MaxSearchSuppliers): a recursive walk down each supplier's idx_purchase_bills_tenant_supplier_created,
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
             FROM   purchase.bills y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.supplier_id
             AND    (sqlc.narg('status')::text IS NULL OR y.status = sqlc.narg('status')::text)
             AND    (sqlc.narg('bill_from')::date IS NULL OR y.bill_date >= sqlc.narg('bill_from')::date)
             AND    (sqlc.narg('bill_to')::date IS NULL OR y.bill_date <= sqlc.narg('bill_to')::date)
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.supplier_id, x.id, x.created_at, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.bills y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.supplier_id
             AND    (sqlc.narg('status')::text IS NULL OR y.status = sqlc.narg('status')::text)
             AND    (sqlc.narg('bill_from')::date IS NULL OR y.bill_date >= sqlc.narg('bill_from')::date)
             AND    (sqlc.narg('bill_to')::date IS NULL OR y.bill_date <= sqlc.narg('bill_to')::date)
             AND    (y.created_at, y.id) < (w.created_at, w.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id, s.name AS supplier_name, t.invoice_no, t.bill_date, t.due_on, t.review,
       t.total_paise, t.outstanding_paise, t.created_at, t.status
FROM   (SELECT w.id, w.created_at FROM walk w ORDER BY w.created_at DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.bills t ON t.id = p.id
JOIN   purchase.suppliers s ON s.id = t.supplier_id
ORDER  BY p.created_at DESC, p.id DESC;

-- name: SearchBillIDsByInvoice :many
-- The bills the list's search names: the supplier's invoice number starts with ref_key (validate.DocKey's
-- form, a range of idx_purchase_bills_tenant_invoice_key in byte order, which row-level security lets an
-- index serve, unlike LIKE), or number_seq is the bill's own.
SELECT b.id
FROM   purchase.bills b
WHERE  b.tenant_id = sqlc.arg('tenant_id')
AND    b.invoice_key COLLATE "C" >= sqlc.arg('ref_key')::text
AND    b.invoice_key COLLATE "C" < sqlc.arg('ref_key')::text || chr(1114111)
UNION
SELECT b.id
FROM   purchase.bills b
WHERE  b.tenant_id = sqlc.arg('tenant_id')
AND    b.number_seq = sqlc.narg('number_seq')::bigint
LIMIT  sqlc.arg('row_limit');

-- name: ListBillsPageByIDs :many
-- ListBillsPage of the bills a search by invoice number named (at most query.MaxSearchDocuments).
SELECT b.id, b.number_seq, b.supplier_id, s.name AS supplier_name, b.invoice_no, b.bill_date, b.due_on, b.review,
       b.total_paise, b.outstanding_paise, b.created_at, b.status
FROM   purchase.bills b
JOIN   purchase.suppliers s ON s.id = b.supplier_id
WHERE  b.tenant_id = sqlc.arg('tenant_id')
AND    b.id = ANY(sqlc.arg('ids')::uuid[])
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR b.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.narg('status')::text IS NULL OR b.status = sqlc.narg('status')::text)
AND    (sqlc.narg('bill_from')::date IS NULL OR b.bill_date >= sqlc.narg('bill_from')::date)
AND    (sqlc.narg('bill_to')::date IS NULL OR b.bill_date <= sqlc.narg('bill_to')::date)
AND    (b.created_at, b.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY b.created_at DESC, b.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListPayablesPage :many
-- What is owed, by due date then id (keyset): the open bills and the open opening payables, what the
-- company owed at the cut-over (migration 20261210040002), each arm walking its own index to the page (its
-- own ORDER BY and LIMIT) and the two pages merged in due-date order. The reader plans it with its values
-- (readList), so each filter folds into its own index (lane PL): the company idx_purchase_bills_payables and
-- idx_purchase_opening_payables_payables; the opening bills without a number
-- idx_purchase_opening_payables_unnumbered. One supplier's payables read ListPayablesPageOfSupplier. kind is
-- `bill` or `opening_bill`; an opening has no LeadKart number (0) and carries the old books' bill number as
-- its invoice_no; an advance paid (outstanding below zero) is never listed. min_days_past_due /
-- max_days_past_due bound an ageing bucket by days past due at today (negative = not yet due), written as a
-- due-date range of the index (due_on <= today - min, due_on >= today - max) so a bucket reads its own dates,
-- never every open payable; a bucket of NULL bounds is open on that side. missing_bill_number narrows to the
-- opening bills imported without a number (?missing=bill_number, lane OA round 1): no LeadKart bill misses
-- its number, so the bills arm reads nothing.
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
    AND    (sqlc.narg('min_days_past_due')::integer IS NULL OR o.due_on <= sqlc.arg('today')::date - sqlc.narg('min_days_past_due')::integer)
    AND    (sqlc.narg('max_days_past_due')::integer IS NULL OR o.due_on >= sqlc.arg('today')::date - sqlc.narg('max_days_past_due')::integer)
    AND    (o.due_on, o.id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid)
    ORDER  BY o.due_on, o.id
    LIMIT  sqlc.arg('row_limit'))
) p
JOIN   purchase.suppliers s ON s.id = p.supplier_id
ORDER  BY p.due_on, p.id
LIMIT  sqlc.arg('row_limit');

-- name: ListPayablesPageOfSupplier :many
-- ListPayablesPage of one supplier (same rows, filters and keyset): each arm is a recursive walk down the
-- supplier's idx_purchase_bills_supplier_payables / idx_purchase_opening_payables_supplier_payables (the
-- opening bills without a number: idx_purchase_opening_payables_supplier_unnumbered, whose predicate is that
-- filter, so a seek never reads past a numbered bill: fix round 1b), every
-- step a LIMIT 1 seek after the previous payable (the first after the cursor), at most a page of steps an
-- arm; the page is the first of the two walks by due date (one sort of at most two pages), then named. Why
-- this shape (lane PL fix round 1, C-1): the planner prices one supplier's payables at its table frequency
-- times the company's share, a few tens for a supplier with pages of them, and then reads them all and sorts
-- them.
-- A LIMIT 1 seek walks: every seek binds the supplier and its bound as parameters of a LATERAL (the
-- cursor behind OFFSET 0), so every supplier shares one parameterised plan, priced at the average
-- supplier's per-seek estimate. That plan is gated at the seed's estimate (1 row a seek) and at a denser
-- seed's (3 to 6 rows, fix round 1d); a higher estimate favours the walk (the LIMIT discounts it).
-- A page never reads the supplier's history.
WITH RECURSIVE
bill_walk AS (
    SELECT x.*, 1 AS n
    FROM   (SELECT sqlc.arg('supplier_id')::uuid AS supplier_id, sqlc.arg('cursor_due_on')::date AS due_on, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.number_seq, y.supplier_id, y.invoice_no, y.bill_date, y.due_on, y.review, y.total_paise, y.outstanding_paise
             FROM   purchase.bills y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = c.supplier_id
             AND    y.outstanding_paise > 0
             AND    NOT sqlc.arg('missing_bill_number')::boolean
             AND    (sqlc.narg('min_days_past_due')::integer IS NULL OR y.due_on <= sqlc.arg('today')::date - sqlc.narg('min_days_past_due')::integer)
             AND    (sqlc.narg('max_days_past_due')::integer IS NULL OR y.due_on >= sqlc.arg('today')::date - sqlc.narg('max_days_past_due')::integer)
             AND    (y.due_on, y.id) > (c.due_on, c.id)
             ORDER  BY y.due_on, y.id
             LIMIT  1) x
    UNION ALL
    SELECT x.*, w.n + 1
    FROM   bill_walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.number_seq, y.supplier_id, y.invoice_no, y.bill_date, y.due_on, y.review, y.total_paise, y.outstanding_paise
             FROM   purchase.bills y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = w.supplier_id
             AND    y.outstanding_paise > 0
             AND    NOT sqlc.arg('missing_bill_number')::boolean
             AND    (sqlc.narg('min_days_past_due')::integer IS NULL OR y.due_on <= sqlc.arg('today')::date - sqlc.narg('min_days_past_due')::integer)
             AND    (sqlc.narg('max_days_past_due')::integer IS NULL OR y.due_on >= sqlc.arg('today')::date - sqlc.narg('max_days_past_due')::integer)
             AND    (y.due_on, y.id) > (w.due_on, w.id)
             ORDER  BY y.due_on, y.id
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
opening_walk AS (
    SELECT x.*, 1 AS n
    FROM   (SELECT sqlc.arg('supplier_id')::uuid AS supplier_id, sqlc.arg('cursor_due_on')::date AS due_on, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.supplier_id, y.number, y.bill_date, y.due_on, COALESCE(y.bill_amount_paise, y.open_paise) AS total_paise, y.outstanding_paise
             FROM   purchase.opening_payables y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = c.supplier_id
             AND    y.outstanding_paise > 0
             AND    (NOT sqlc.arg('missing_bill_number')::boolean OR (y.kind = 'bill' AND y.number = ''))
             AND    (sqlc.narg('min_days_past_due')::integer IS NULL OR y.due_on <= sqlc.arg('today')::date - sqlc.narg('min_days_past_due')::integer)
             AND    (sqlc.narg('max_days_past_due')::integer IS NULL OR y.due_on >= sqlc.arg('today')::date - sqlc.narg('max_days_past_due')::integer)
             AND    (y.due_on, y.id) > (c.due_on, c.id)
             ORDER  BY y.due_on, y.id
             LIMIT  1) x
    UNION ALL
    SELECT x.*, w.n + 1
    FROM   opening_walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.supplier_id, y.number, y.bill_date, y.due_on, COALESCE(y.bill_amount_paise, y.open_paise) AS total_paise, y.outstanding_paise
             FROM   purchase.opening_payables y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = w.supplier_id
             AND    y.outstanding_paise > 0
             AND    (NOT sqlc.arg('missing_bill_number')::boolean OR (y.kind = 'bill' AND y.number = ''))
             AND    (sqlc.narg('min_days_past_due')::integer IS NULL OR y.due_on <= sqlc.arg('today')::date - sqlc.narg('min_days_past_due')::integer)
             AND    (sqlc.narg('max_days_past_due')::integer IS NULL OR y.due_on >= sqlc.arg('today')::date - sqlc.narg('max_days_past_due')::integer)
             AND    (y.due_on, y.id) > (w.due_on, w.id)
             ORDER  BY y.due_on, y.id
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT p.kind, p.id, p.number_seq, p.supplier_id, s.name AS supplier_name, p.invoice_no, p.bill_date, p.due_on, p.review,
       p.total_paise, p.outstanding_paise,
       (sqlc.arg('today')::date - p.due_on)::integer AS days_past_due
FROM (
    SELECT k.* FROM (
        SELECT 'bill'::text AS kind, w.id, w.number_seq, w.supplier_id, w.invoice_no, w.bill_date, w.due_on, w.review,
               w.total_paise, w.outstanding_paise
        FROM   bill_walk w
        UNION ALL
        SELECT 'opening_bill'::text, w.id, 0::bigint, w.supplier_id, w.number, w.bill_date, w.due_on, 'ok'::text,
               w.total_paise, w.outstanding_paise
        FROM   opening_walk w
    ) k
    ORDER  BY k.due_on, k.id
    LIMIT  sqlc.arg('row_limit')::integer
) p
JOIN   purchase.suppliers s ON s.id = p.supplier_id
ORDER  BY p.due_on, p.id;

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
AND    b.status = 'live' -- a cancelled bill covers nothing
ORDER  BY b.created_at DESC, b.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: SupplierStatement :many
-- One supplier's ledger: bills (credit), payments and debit notes (debit), and the opening payables of the
-- cut-over (`opening_bill`, migration 20261210040002: what was owed is a credit, an advance paid a debit;
-- `opening_on_account`, an on-account payment of the old books, migration 20261214210001: a debit;
-- doc_number is the old books' bill or voucher number, empty for the other documents), newest first, keyset
-- on (created_at, id) DESC. Each of the documents is a recursive walk down its (tenant, supplier,
-- created_at) index, every step a LIMIT 1 seek after the previous document (the first after the cursor), at
-- most a page of steps a document; the page is the newest of those walks (one sort of at most a page a walk). Why this shape (lane PL fix round 1, C-1): the planner prices one supplier's documents at its table
-- frequency times the company's share, a few tens for a supplier with pages of them, and then reads them all
-- and sorts them.
-- A LIMIT 1 seek walks: every seek binds the supplier and its bound as parameters of a LATERAL (the
-- cursor behind OFFSET 0), so every supplier shares one parameterised plan, priced at the average
-- supplier's per-seek estimate. That plan is gated at the seed's estimate (1 row a seek) and at a denser
-- seed's (3 to 6 rows, fix round 1d); a higher estimate favours the walk (the LIMIT discounts it).
-- A page reads at most one a walk of pages, never the supplier's ledger.
WITH RECURSIVE
bill_walk AS (
    SELECT x.*, 1 AS n
    FROM   (SELECT sqlc.arg('supplier_id')::uuid AS supplier_id, sqlc.arg('cursor_created_at')::timestamptz AS created_at, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'bill'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number, y.bill_date AS doc_date,
                    0::bigint AS debit_paise, y.total_paise AS credit_paise, y.created_at
             FROM   purchase.bills y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = c.supplier_id
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.*, w.n + 1
    FROM   bill_walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'bill'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number, y.bill_date AS doc_date,
                    0::bigint AS debit_paise, y.total_paise AS credit_paise, y.created_at
             FROM   purchase.bills y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = w.supplier_id
             AND    (y.created_at, y.id) < (w.created_at, w.doc_id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
payment_walk AS (
    SELECT x.*, 1 AS n
    FROM   (SELECT sqlc.arg('supplier_id')::uuid AS supplier_id, sqlc.arg('cursor_created_at')::timestamptz AS created_at, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'payment'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number, y.paid_on AS doc_date,
                    y.amount_paise AS debit_paise, 0::bigint AS credit_paise, y.created_at
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = c.supplier_id
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.*, w.n + 1
    FROM   payment_walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'payment'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number, y.paid_on AS doc_date,
                    y.amount_paise AS debit_paise, 0::bigint AS credit_paise, y.created_at
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = w.supplier_id
             AND    (y.created_at, y.id) < (w.created_at, w.doc_id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
-- a debit note is dated on the business day it was issued: its UTC instant at the company's offset
-- (company.BusinessDay, the one rule; Go passes its BusinessDayOffsetMinutes), not the UTC day nor a zone of
-- SQL's own; the walk seeks idx_purchase_dn_supplier_statement, whose predicate is the status below, so a
-- seek never reads past a debit note the ledger skips (fix round 1b)
debit_note_walk AS (
    SELECT x.*, 1 AS n
    FROM   (SELECT sqlc.arg('supplier_id')::uuid AS supplier_id, sqlc.arg('cursor_created_at')::timestamptz AS created_at, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'debit_note'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number,
                    ((y.created_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('business_day_offset_minutes')::int))::date AS doc_date,
                    y.amount_paise AS debit_paise, 0::bigint AS credit_paise, y.created_at
             FROM   purchase.debit_notes y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = c.supplier_id
             AND    (y.status IN ('issued', 'cancelled') OR (y.status = 'pending' AND y.bill_id IS NOT NULL))
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.*, w.n + 1
    FROM   debit_note_walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'debit_note'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number,
                    ((y.created_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('business_day_offset_minutes')::int))::date AS doc_date,
                    y.amount_paise AS debit_paise, 0::bigint AS credit_paise, y.created_at
             FROM   purchase.debit_notes y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = w.supplier_id
             AND    (y.status IN ('issued', 'cancelled') OR (y.status = 'pending' AND y.bill_id IS NOT NULL))
             AND    (y.created_at, y.id) < (w.created_at, w.doc_id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
-- a cancelled bill, payment or debit note stays in the ledger and is reversed on the day it was cancelled
bill_cancel_walk AS (
    SELECT x.*, 1 AS n
    FROM   (SELECT sqlc.arg('supplier_id')::uuid AS supplier_id, sqlc.arg('cursor_created_at')::timestamptz AS created_at, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'bill_cancellation'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number,
                    ((y.cancelled_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('business_day_offset_minutes')::int))::date AS doc_date,
                    y.total_paise AS debit_paise, 0::bigint AS credit_paise, y.cancelled_at AS created_at
             FROM   purchase.bills y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = c.supplier_id AND y.status = 'cancelled'
             AND    (y.cancelled_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.cancelled_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.*, w.n + 1
    FROM   bill_cancel_walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'bill_cancellation'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number,
                    ((y.cancelled_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('business_day_offset_minutes')::int))::date AS doc_date,
                    y.total_paise AS debit_paise, 0::bigint AS credit_paise, y.cancelled_at AS created_at
             FROM   purchase.bills y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = w.supplier_id AND y.status = 'cancelled'
             AND    (y.cancelled_at, y.id) < (w.created_at, w.doc_id)
             ORDER  BY y.cancelled_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
payment_cancel_walk AS (
    SELECT x.*, 1 AS n
    FROM   (SELECT sqlc.arg('supplier_id')::uuid AS supplier_id, sqlc.arg('cursor_created_at')::timestamptz AS created_at, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'payment_cancellation'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number,
                    ((y.cancelled_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('business_day_offset_minutes')::int))::date AS doc_date,
                    0::bigint AS debit_paise, y.amount_paise AS credit_paise, y.cancelled_at AS created_at
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = c.supplier_id AND y.cancelled_at IS NOT NULL
             AND    (y.cancelled_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.cancelled_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.*, w.n + 1
    FROM   payment_cancel_walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'payment_cancellation'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number,
                    ((y.cancelled_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('business_day_offset_minutes')::int))::date AS doc_date,
                    0::bigint AS debit_paise, y.amount_paise AS credit_paise, y.cancelled_at AS created_at
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = w.supplier_id AND y.cancelled_at IS NOT NULL
             AND    (y.cancelled_at, y.id) < (w.created_at, w.doc_id)
             ORDER  BY y.cancelled_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
debit_note_cancel_walk AS (
    SELECT x.*, 1 AS n
    FROM   (SELECT sqlc.arg('supplier_id')::uuid AS supplier_id, sqlc.arg('cursor_created_at')::timestamptz AS created_at, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'debit_note_cancellation'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number,
                    ((y.cancelled_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('business_day_offset_minutes')::int))::date AS doc_date,
                    0::bigint AS debit_paise, y.amount_paise AS credit_paise, y.cancelled_at AS created_at
             FROM   purchase.debit_notes y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = c.supplier_id AND y.status = 'cancelled'
             AND    (y.cancelled_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.cancelled_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.*, w.n + 1
    FROM   debit_note_cancel_walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, 'debit_note_cancellation'::text AS kind, y.id AS doc_id, y.number_seq, ''::text AS doc_number,
                    ((y.cancelled_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('business_day_offset_minutes')::int))::date AS doc_date,
                    0::bigint AS debit_paise, y.amount_paise AS credit_paise, y.cancelled_at AS created_at
             FROM   purchase.debit_notes y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = w.supplier_id AND y.status = 'cancelled'
             AND    (y.cancelled_at, y.id) < (w.created_at, w.doc_id)
             ORDER  BY y.cancelled_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
opening_walk AS (
    SELECT x.*, 1 AS n
    FROM   (SELECT sqlc.arg('supplier_id')::uuid AS supplier_id, sqlc.arg('cursor_created_at')::timestamptz AS created_at, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, CASE WHEN y.kind = 'on_account' THEN 'opening_on_account' ELSE 'opening_bill' END::text AS kind, y.id AS doc_id,
                    0::bigint AS number_seq, y.number AS doc_number, y.bill_date AS doc_date,
                    GREATEST(-y.open_paise, 0)::bigint AS debit_paise, GREATEST(y.open_paise, 0)::bigint AS credit_paise, y.created_at
             FROM   purchase.opening_payables y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = c.supplier_id AND y.cancelled_at IS NULL
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.*, w.n + 1
    FROM   opening_walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, CASE WHEN y.kind = 'on_account' THEN 'opening_on_account' ELSE 'opening_bill' END::text AS kind, y.id AS doc_id,
                    0::bigint AS number_seq, y.number AS doc_number, y.bill_date AS doc_date,
                    GREATEST(-y.open_paise, 0)::bigint AS debit_paise, GREATEST(y.open_paise, 0)::bigint AS credit_paise, y.created_at
             FROM   purchase.opening_payables y
             WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.supplier_id = w.supplier_id AND y.cancelled_at IS NULL
             AND    (y.created_at, y.id) < (w.created_at, w.doc_id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT kind, doc_id, number_seq, doc_number, doc_date, debit_paise, credit_paise, created_at FROM (
    SELECT kind, doc_id, number_seq, doc_number, doc_date, debit_paise, credit_paise, created_at FROM bill_walk
    UNION ALL
    SELECT kind, doc_id, number_seq, doc_number, doc_date, debit_paise, credit_paise, created_at FROM payment_walk
    UNION ALL
    SELECT kind, doc_id, number_seq, doc_number, doc_date, debit_paise, credit_paise, created_at FROM debit_note_walk
    UNION ALL
    SELECT kind, doc_id, number_seq, doc_number, doc_date, debit_paise, credit_paise, created_at FROM bill_cancel_walk
    UNION ALL
    SELECT kind, doc_id, number_seq, doc_number, doc_date, debit_paise, credit_paise, created_at FROM payment_cancel_walk
    UNION ALL
    SELECT kind, doc_id, number_seq, doc_number, doc_date, debit_paise, credit_paise, created_at FROM debit_note_cancel_walk
    UNION ALL
    SELECT kind, doc_id, number_seq, doc_number, doc_date, debit_paise, credit_paise, created_at FROM opening_walk
) AS ledger
ORDER  BY created_at DESC, doc_id DESC
LIMIT  sqlc.arg('row_limit')::integer;

-- name: SupplierBalance :one
-- What the company owes one supplier: the outstanding amount of its bills and of its open opening payables
-- (migration 20261210040002), and what stands to the company's credit: the advances paid on account, the
-- opening advances (an opening payable below zero) and the debit notes that lowered no bill (the statement
-- lists them all, so the two always agree). The credit is purchase.supplier_on_account_paise (migration
-- 20261214210004), the one definition the due-bill alert reads too.
SELECT (coalesce((SELECT sum(b.outstanding_paise) FROM purchase.bills b
                  WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.supplier_id = sqlc.arg('supplier_id')), 0)
        + coalesce((SELECT sum(o.outstanding_paise) FROM purchase.opening_payables o
                  WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.supplier_id = sqlc.arg('supplier_id') AND o.cancelled_at IS NULL AND o.outstanding_paise > 0), 0))::bigint AS outstanding_paise,
       purchase.supplier_on_account_paise(sqlc.arg('tenant_id'), sqlc.arg('supplier_id'))::bigint AS on_account_paise;
