-- Orders module — the receivables projection (what customers owe, one row per invoice).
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
-- one invoice's credit notes). A no-op while the order has no invoice yet.
INSERT INTO orders.receivables (
    tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
    billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id,
    due_on, in_cheques_paise
)
SELECT i.tenant_id, i.id, i.order_id, o.customer_lead_id, i.number_display, i.issued_at,
       i.grand_total_paise, pay.net, cn.total, i.grand_total_paise - pay.net - cn.total + bc.total, now(), i.issued_by_membership_id,
       i.due_on, chq.total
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
         -- money promised by cheques still in hand or at the bank; not subtracted from what is owed
         SELECT COALESCE(SUM(a.amount_paise), 0)::bigint AS total
         FROM   orders.cheque_allocations a
         JOIN   orders.cheques k ON k.tenant_id = a.tenant_id AND k.id = a.cheque_id
         WHERE  a.tenant_id = i.tenant_id AND a.order_id = i.order_id
         AND    k.state IN ('in_hand', 'deposited')) chq
CROSS  JOIN LATERAL (
         -- the customer's bounce charge is owed on top of the bill: each return's charge lands on the
         -- cheque's first order (lowest id) so a cheque over several orders charges once
         SELECT COALESCE(SUM(r.customer_charge_paise), 0)::bigint AS total
         FROM   orders.cheque_allocations a
         JOIN   orders.cheque_returns r ON r.tenant_id = a.tenant_id AND r.cheque_id = a.cheque_id
         WHERE  a.tenant_id = i.tenant_id AND a.order_id = i.order_id
         AND    NOT EXISTS (SELECT 1 FROM orders.cheque_allocations a2
                            WHERE  a2.tenant_id = a.tenant_id AND a2.cheque_id = a.cheque_id AND a2.order_id < a.order_id)) bc
WHERE  i.tenant_id = sqlc.arg('tenant_id')
AND    i.order_id  = sqlc.arg('order_id')
ON CONFLICT (tenant_id, invoice_id) DO UPDATE SET
    in_cheques_paise  = EXCLUDED.in_cheques_paise,
    received_paise    = EXCLUDED.received_paise,
    credited_paise    = EXCLUDED.credited_paise,
    outstanding_paise = EXCLUDED.outstanding_paise,
    updated_at        = EXCLUDED.updated_at;

-- name: OrderOfInvoice :one
-- The order an invoice belongs to (a credit note needs it to take the order lock).
SELECT order_id
FROM   orders.invoices
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('invoice_id');
