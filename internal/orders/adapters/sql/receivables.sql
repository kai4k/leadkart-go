-- Orders module — the receivables projection (what customers owe, one row per invoice or opening receivable).
-- A customer's money is one aggregate under one lock (owner 2026-12-15): every write that changes what a customer
-- owes takes the customer's money lock (LockCustomerAccount, an advisory transaction lock on tenant + lead) and no
-- order row lock, and recomputes the row in that transaction; the adapter checks the lock is held for every customer
-- a refresh returns (MoneyLockHeld). An invoice's row is opened by orders.invoice_issued.v1, in a money transaction.
-- Read by the Home summary (orders_home_figures.sql). See migration 20261126100016.

-- name: RefreshReceivable :many
-- Recomputes the order's receivable from the source rows (bounded: one order's payments and
-- write-offs, and one invoice's credit notes and applications; the order has one invoice, uq_orders_invoices_order).
-- A no-op while the order has no invoice yet. A write-off settles the balance without a payment, and a
-- bounced cheque's charge is owed on top of the bill:
-- outstanding = billed - net (refunds and cheque returns negative) - credited - written off + bounce
-- charges - applied in + applied out, each term on its own column (charges_paise, GOR-M14), so the row adds up
-- (orders_receivables_adds_up_check). Applied in is the net of the applications with the invoice as target, applied out
-- with it as source (an application counts +amount, its reversal -amount), read through idx_orders_credit_apps_target
-- and idx_orders_credit_apps_source. No transfer out is read: a settlement writes one only for an order never
-- invoiced, which has no receivable. The author is the invoice's issuer pair (migration 20261217010004). It answers
-- the customer of the row it wrote (none while the order has no invoice), for the money-lock check.
INSERT INTO orders.receivables (
    tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
    billed_paise, received_paise, credited_paise, written_off_paise, outstanding_paise, updated_at, created_by_membership_id,
    operator_person_id, due_on, in_cheques_paise, charges_paise, applied_in_paise, applied_out_paise
)
SELECT i.tenant_id, i.id, i.order_id, o.customer_lead_id, i.number_display, i.issued_at,
       i.grand_total_paise, pay.net, cn.total, wo.total,
       i.grand_total_paise - pay.net - cn.total - wo.total + bc.total - ai.total + ao.total, now(),
       i.issued_by_membership_id, i.issued_by_operator_person_id, i.due_on, chq.total, bc.total, ai.total, ao.total
FROM   orders.invoices i
JOIN   orders.orders   o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
CROSS  JOIN LATERAL (
         SELECT COALESCE(SUM(CASE WHEN p.kind IN ('refund', 'cheque_return') THEN -p.amount_paise ELSE p.amount_paise END), 0)::bigint AS net
         FROM   orders.payments p
         WHERE  p.tenant_id = i.tenant_id AND p.order_id = i.order_id) pay
CROSS  JOIN LATERAL (
         -- customer credit set against the invoice: its net applications as the target
         SELECT COALESCE(SUM(CASE WHEN a.reverses_id IS NULL THEN a.amount_paise ELSE -a.amount_paise END), 0)::bigint AS total
         FROM   orders.credit_applications a
         WHERE  a.tenant_id = i.tenant_id AND a.target_id = i.id AND a.target_kind = 'invoice') ai
CROSS  JOIN LATERAL (
         -- the invoice's own credit used (an overpaid invoice): its net applications as the source
         SELECT COALESCE(SUM(CASE WHEN a.reverses_id IS NULL THEN a.amount_paise ELSE -a.amount_paise END), 0)::bigint AS total
         FROM   orders.credit_applications a
         WHERE  a.tenant_id = i.tenant_id AND a.source_id = i.id AND a.source_kind = 'invoice') ao
CROSS  JOIN LATERAL (
         SELECT COALESCE(SUM(c.amount_paise), 0)::bigint AS total
         FROM   orders.credit_notes c
         WHERE  c.tenant_id = i.tenant_id AND c.invoice_id = i.id) cn
CROSS  JOIN LATERAL (
         -- a reversal takes its write-off back
         SELECT COALESCE(SUM(CASE WHEN w.reverses_id IS NULL THEN w.amount_paise ELSE -w.amount_paise END), 0)::bigint AS total
         FROM   orders.write_offs w
         WHERE  w.tenant_id = i.tenant_id AND w.order_id = i.order_id) wo
CROSS  JOIN LATERAL (
         -- money promised by cheques still in hand or at the bank; not subtracted from what is owed. The
         -- order's allocations are read through idx_orders_cheque_allocations_order and each one's cheque
         -- state by a sub-select on its key (cheques_pkey), not a join: a join made the pkey's cheque_id
         -- order look useful for a merge join with cheques, and with the outer row's company unknown to the
         -- planner (its tenant prefix costed at ~n/ndistinct rows) the pkey, walking the company's
         -- allocations with the order as a non-leading condition, won within the 1% cost fuzz
         SELECT COALESCE(SUM(a.amount_paise), 0)::bigint AS total
         FROM   orders.cheque_allocations a
         WHERE  a.tenant_id = i.tenant_id AND a.order_id = i.order_id
         AND    (SELECT k.state FROM orders.cheques k
                 WHERE  k.tenant_id = a.tenant_id AND k.id = a.cheque_id) IN ('in_hand', 'deposited')) chq
CROSS  JOIN LATERAL (
         -- the customer's bounce charge is owed on top of the bill: each return names the order that
         -- owes it, fixed at the bounce (idx_orders_cheque_returns_charged_order), so re-allocating the
         -- cheque never drops or moves it
         SELECT COALESCE(SUM(r.customer_charge_paise), 0)::bigint AS total
         FROM   orders.cheque_returns r
         WHERE  r.tenant_id = i.tenant_id AND r.charged_order_id = i.order_id) bc
WHERE  i.tenant_id = sqlc.arg('tenant_id')
AND    i.order_id  = sqlc.arg('order_id')
ON CONFLICT (tenant_id, invoice_id) DO UPDATE SET
    in_cheques_paise  = EXCLUDED.in_cheques_paise,
    received_paise    = EXCLUDED.received_paise,
    credited_paise    = EXCLUDED.credited_paise,
    written_off_paise = EXCLUDED.written_off_paise,
    charges_paise     = EXCLUDED.charges_paise,
    applied_in_paise  = EXCLUDED.applied_in_paise,
    applied_out_paise = EXCLUDED.applied_out_paise,
    outstanding_paise = EXCLUDED.outstanding_paise,
    updated_at        = EXCLUDED.updated_at
RETURNING customer_lead_id;

-- name: OrderOfInvoice :one
-- The order an invoice belongs to (a credit note refreshes that order's receivable).
SELECT order_id
FROM   orders.invoices
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('invoice_id');

-- name: RefreshOpeningReceivable :many
-- Recomputes the receivable of each named opening receivable (migration 20261210040001) from its source
-- row, under the customers' money locks: outstanding = open. (A posted opening's row is inserted by
-- InsertOpeningReceivableRows, a filled number written by SetOpeningReceivableNumber: neither recomputes.) An
-- opening takes no payment (money for it is a receipt applied to it: migration 20261217010001), write-off,
-- bounce charge or cheque, so those stay 0; credited is its credit notes (returns), and the row adds up
-- (orders_receivables_adds_up_check); a negative open amount (a credit) stays negative. The bill date is
-- the row's issue instant: midnight UTC of it, whatever the session's time zone. The number is the
-- opening's. What applications moved is recomputed as the invoice's is: applied in, the net applications with the
-- opening as target (idx_orders_credit_apps_target); applied out, with it as source (idx_orders_credit_apps_source, an
-- opening credit used); outstanding = open - credited - applied in + applied out, so the row adds up. It answers the customers of
-- the rows it wrote, for the money-lock check.
INSERT INTO orders.receivables (
    tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, due_on,
    billed_paise, received_paise, credited_paise, written_off_paise, charges_paise, in_cheques_paise,
    outstanding_paise, updated_at, created_by_membership_id, operator_person_id, applied_in_paise, applied_out_paise
)
SELECT r.tenant_id, r.id, r.customer_lead_id, r.number, (r.bill_date::timestamp AT TIME ZONE 'UTC'), r.due_on,
       CASE WHEN r.cancelled_at IS NULL THEN r.open_paise ELSE 0 END, 0, cr.total, 0, 0, 0,
       CASE WHEN r.cancelled_at IS NULL THEN r.open_paise ELSE 0 END - cr.total - ai.total + ao.total, now(), r.created_by_membership_id, r.operator_person_id, ai.total, ao.total
FROM   orders.opening_receivables r
CROSS  JOIN LATERAL (
         SELECT COALESCE(SUM(c.amount_paise), 0)::bigint AS total
         FROM   orders.credit_notes c
         WHERE  c.tenant_id = r.tenant_id AND c.opening_receivable_id = r.id) cr
CROSS  JOIN LATERAL (
         SELECT COALESCE(SUM(CASE WHEN a.reverses_id IS NULL THEN a.amount_paise ELSE -a.amount_paise END), 0)::bigint AS total
         FROM   orders.credit_applications a
         WHERE  a.tenant_id = r.tenant_id AND a.target_id = r.id AND a.target_kind = 'opening') ai
CROSS  JOIN LATERAL (
         SELECT COALESCE(SUM(CASE WHEN a.reverses_id IS NULL THEN a.amount_paise ELSE -a.amount_paise END), 0)::bigint AS total
         FROM   orders.credit_applications a
         WHERE  a.tenant_id = r.tenant_id AND a.source_id = r.id AND a.source_kind = 'opening') ao
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.id = ANY(sqlc.arg('ids')::uuid[])
ON CONFLICT (tenant_id, document_kind, document_id) DO UPDATE SET
    invoice_number    = EXCLUDED.invoice_number,
    received_paise    = EXCLUDED.received_paise,
    credited_paise    = EXCLUDED.credited_paise,
    applied_in_paise  = EXCLUDED.applied_in_paise,
    applied_out_paise = EXCLUDED.applied_out_paise,
    outstanding_paise = EXCLUDED.outstanding_paise,
    updated_at        = EXCLUDED.updated_at
RETURNING customer_lead_id;
