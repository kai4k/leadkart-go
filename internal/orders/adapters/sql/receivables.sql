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
-- write-offs, and one invoice's credit notes; the order has one invoice, uq_orders_invoices_order).
-- A no-op while the order has no invoice yet. A write-off settles the balance without a payment:
-- outstanding = billed - net - credited - written off. (The receivables work adds + bounce charges
-- and counts a cheque_return as negative: see BFF_API_CHANGES §5c "For the integrator".)
INSERT INTO orders.receivables (
    tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
    billed_paise, received_paise, credited_paise, written_off_paise, outstanding_paise, updated_at, created_by_membership_id
)
SELECT i.tenant_id, i.id, i.order_id, o.customer_lead_id, i.number_display, i.issued_at,
       i.grand_total_paise, pay.net, cn.total, wo.total, i.grand_total_paise - pay.net - cn.total - wo.total, now(), i.issued_by_membership_id
FROM   orders.invoices i
JOIN   orders.orders   o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
CROSS  JOIN LATERAL (
         SELECT COALESCE(SUM(CASE WHEN p.kind = 'refund' THEN -p.amount_paise ELSE p.amount_paise END), 0)::bigint AS net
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
WHERE  i.tenant_id = sqlc.arg('tenant_id')
AND    i.order_id  = sqlc.arg('order_id')
ON CONFLICT (tenant_id, invoice_id) DO UPDATE SET
    received_paise    = EXCLUDED.received_paise,
    credited_paise    = EXCLUDED.credited_paise,
    written_off_paise = EXCLUDED.written_off_paise,
    outstanding_paise = EXCLUDED.outstanding_paise,
    updated_at        = EXCLUDED.updated_at;

-- name: OrderOfInvoice :one
-- The order an invoice belongs to (a credit note needs it to take the order lock).
SELECT order_id
FROM   orders.invoices
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('invoice_id');
