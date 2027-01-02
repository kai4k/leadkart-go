-- Orders module: the sales ledger projection (what a member billed). Written in the
-- transaction that issues an invoice or a credit note; read by the sales-target roll-up and
-- the Home sales numbers. See migration 20261130020002.

-- name: InsertSalesLedgerForInvoice :exec
-- One row per invoice line, credited to the order's seller. The measure is quantity times the
-- sale price (pre-tax), the one the order subtotal and the Home use. The author is the invoice's issuer pair
-- (migration 20261217010005): an operator's invoice stores the person and no membership.
INSERT INTO orders.sales_ledger (
    tenant_id, source_id, line_no, kind, seller_membership_id, customer_lead_id,
    product_id, occurred_at, paise, quantity, created_by_membership_id, created_by_operator_person_id
)
SELECT i.tenant_id, i.id, (l.n - 1)::int, 'invoice', o.seller_membership_id, o.customer_lead_id,
       (l.item->>'product_id')::uuid, i.issued_at,
       ((l.item->>'quantity')::bigint * (l.item->>'unit_sale_paise')::bigint),
       (l.item->>'quantity')::bigint, i.issued_by_membership_id, i.issued_by_operator_person_id
FROM   orders.invoices i
JOIN   orders.orders   o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
CROSS  JOIN LATERAL jsonb_array_elements(i.line_items) WITH ORDINALITY AS l(item, n)
WHERE  i.tenant_id = sqlc.arg('tenant_id')
AND    i.id        = sqlc.arg('invoice_id')
ON CONFLICT (tenant_id, source_id, line_no) DO NOTHING;

-- name: InsertSalesLedgerForCreditNote :exec
-- One negative row per credited line: its product and its exact taxable value (GOR-I6: a credit
-- note carries its lines) and the billed packs it took back, credited to the seller of the invoice's order.
INSERT INTO orders.sales_ledger (
    tenant_id, source_id, line_no, kind, seller_membership_id, customer_lead_id,
    product_id, occurred_at, paise, quantity, created_by_membership_id
)
SELECT c.tenant_id, c.id, (l.n - 1)::int, 'credit_note', o.seller_membership_id, o.customer_lead_id,
       (l.line->>'product_id')::uuid, c.issued_at,
       -((l.line->>'taxable_value_paise')::bigint),
       -coalesce((l.line->>'billed_units')::bigint, 0), c.issued_by_membership_id
FROM   orders.credit_notes c
JOIN   orders.invoices     i ON i.tenant_id = c.tenant_id AND i.id = c.invoice_id
JOIN   orders.orders       o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
CROSS  JOIN LATERAL jsonb_array_elements(c.lines) WITH ORDINALITY AS l(line, n)
WHERE  c.tenant_id = sqlc.arg('tenant_id')
AND    c.id        = sqlc.arg('credit_note_id')
ON CONFLICT (tenant_id, source_id, line_no) DO NOTHING;
