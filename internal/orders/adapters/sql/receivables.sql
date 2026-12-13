-- Orders module — the receivables projection (what customers owe, one row per invoice or opening receivable).
-- Written in the transaction of the invoice, payment or credit note that changes it; read
-- by the Home summary (home_facts.sql). See migration 20261126100016.

-- name: LockOrderForReceivable :exec
-- Serialises the projection writers of ONE order: an invoice, a payment and a credit note
-- of the same order each lock the order row first, so the recompute that follows (a new
-- statement, a new snapshot) always sees the other writer's committed rows. NO KEY UPDATE
-- (review RG1-M2): it conflicts with itself, so the writers still queue, but not with the
-- KEY SHARE lock a foreign-key insert of any other child row of the order takes.
SELECT 1
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('order_id')
FOR    NO KEY UPDATE;

-- name: RefreshReceivable :exec
-- Recomputes the order's receivable from the source rows (bounded: one order's payments and
-- write-offs, and one invoice's credit notes; the order has one invoice, uq_orders_invoices_order).
-- A no-op while the order has no invoice yet. A write-off settles the balance without a payment, and a
-- bounced cheque's charge is owed on top of the bill:
-- outstanding = billed - net (refunds and cheque returns negative) - credited - written off + bounce charges,
-- each term on its own column (charges_paise, GOR-M14), so the row adds up (a CHECK).
INSERT INTO orders.receivables (
    tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
    billed_paise, received_paise, credited_paise, written_off_paise, outstanding_paise, updated_at, created_by_membership_id,
    due_on, in_cheques_paise, charges_paise
)
SELECT i.tenant_id, i.id, i.order_id, o.customer_lead_id, i.number_display, i.issued_at,
       i.grand_total_paise, pay.net, cn.total, wo.total, i.grand_total_paise - pay.net - cn.total - wo.total + bc.total, now(),
       i.issued_by_membership_id, i.due_on, chq.total, bc.total
FROM   orders.invoices i
JOIN   orders.orders   o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
CROSS  JOIN LATERAL (
         SELECT COALESCE(SUM(CASE WHEN p.kind IN ('refund', 'cheque_return') THEN -p.amount_paise ELSE p.amount_paise END), 0)::bigint AS net
         FROM   orders.payments p
         WHERE  p.tenant_id = i.tenant_id AND p.order_id = i.order_id) pay
CROSS  JOIN LATERAL (
         SELECT COALESCE(SUM(c.amount_paise), 0)::bigint AS total
         FROM   orders.credit_notes c
         WHERE  c.tenant_id = i.tenant_id AND c.invoice_id = i.id) cn
CROSS  JOIN LATERAL (
         SELECT COALESCE(SUM(w.amount_paise), 0)::bigint AS total
         FROM   orders.write_offs w
         WHERE  w.tenant_id = i.tenant_id AND w.order_id = i.order_id) wo
CROSS  JOIN LATERAL (
         -- money promised by cheques still in hand or at the bank; not subtracted from what is owed
         SELECT COALESCE(SUM(a.amount_paise), 0)::bigint AS total
         FROM   orders.cheque_allocations a
         JOIN   orders.cheques k ON k.tenant_id = a.tenant_id AND k.id = a.cheque_id
         WHERE  a.tenant_id = i.tenant_id AND a.order_id = i.order_id
         AND    k.state IN ('in_hand', 'deposited')) chq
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
    outstanding_paise = EXCLUDED.outstanding_paise,
    updated_at        = EXCLUDED.updated_at;

-- name: OrderOfInvoice :one
-- The order an invoice belongs to (a credit note needs it to take the order lock).
SELECT order_id
FROM   orders.invoices
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('invoice_id');

-- name: RefreshOpeningReceivable :exec
-- Recomputes the receivable of each named opening receivable (migration 20261210040001) from its source
-- rows, in the transaction of the openings' insert or of a payment of one (bounded: each opening's own
-- payments, through idx_orders_payments_tenant_opening_received): outstanding = open - net payments
-- (refunds negative). An opening takes no credit note, write-off, bounce charge or cheque, so those stay
-- 0 and the row adds up (orders_receivables_adds_up_check); a negative open amount (a credit) stays
-- negative until refunded. The bill date is the row's issue instant: midnight UTC of it, whatever the
-- session's time zone. The number is the opening's: a bill's number filled later (lane OA round 1) is
-- the receivable's from the fill's own refresh.
INSERT INTO orders.receivables (
    tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, due_on,
    billed_paise, received_paise, credited_paise, written_off_paise, charges_paise, in_cheques_paise,
    outstanding_paise, updated_at, created_by_membership_id, operator_person_id
)
SELECT r.tenant_id, r.id, r.customer_lead_id, r.number, (r.bill_date::timestamp AT TIME ZONE 'UTC'), r.due_on,
       r.open_paise, pay.net, 0, 0, 0, 0,
       r.open_paise - pay.net, now(), r.created_by_membership_id, r.operator_person_id
FROM   orders.opening_receivables r
CROSS  JOIN LATERAL (
         SELECT COALESCE(SUM(CASE WHEN p.kind = 'refund' THEN -p.amount_paise ELSE p.amount_paise END), 0)::bigint AS net
         FROM   orders.payments p
         WHERE  p.tenant_id = r.tenant_id AND p.opening_receivable_id = r.id) pay
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.id = ANY(sqlc.arg('ids')::uuid[])
ON CONFLICT (tenant_id, document_kind, document_id) DO UPDATE SET
    invoice_number    = EXCLUDED.invoice_number,
    received_paise    = EXCLUDED.received_paise,
    outstanding_paise = EXCLUDED.outstanding_paise,
    updated_at        = EXCLUDED.updated_at;

-- name: LockOpeningReceivable :one
-- Serialises the payments of ONE opening receivable (each recomputes the receivable from a new snapshot
-- after its insert): its receivable row, locked FOR NO KEY UPDATE like an order's (the opening itself is
-- never updated, so it has no UPDATE policy to lock under). No row: no such opening in the company.
SELECT customer_lead_id
FROM   orders.receivables
WHERE  tenant_id     = sqlc.arg('tenant_id')
AND    document_kind = 'opening'
AND    document_id   = sqlc.arg('opening_receivable_id')
FOR    NO KEY UPDATE;
