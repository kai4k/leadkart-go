-- Orders module: a customer's statement of account (PBI-15), derived from the money facts, never stored.
--
-- Its balance is the dues figure of the customer account by construction: debits less credits over every entry equal
-- the receivables' outstanding less the money on account. Invoices, openings, notes, the invoiced orders' payments,
-- write-offs and bounce charges are orders.RefreshReceivable's terms; a receipt (not cancelled, not pending or held for
-- an order) less its refunds is the money received that is not an order's payment; an application only moves credit
-- between them, so it is listed with no debit or credit.

-- name: ListCustomerStatement :many
-- The brought-forward balance on every row, and the entries of [from_day, to_day] in order. A period with no entry
-- answers one row with an empty kind. Timestamps fall on the company's business day.
WITH inv AS (
    SELECT i.tenant_id, i.id, i.order_id, i.number_display, i.grand_total_paise, i.issued_at
    FROM   orders.invoices i
    WHERE  i.tenant_id = sqlc.arg('tenant_id') AND i.customer_lead_id = sqlc.arg('customer_lead_id')
), rec AS (
    SELECT r.tenant_id, r.id, r.number_seq, r.reference, r.amount_paise, r.received_on, r.created_at
    FROM   orders.receipts r
    WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = sqlc.arg('customer_lead_id')
    AND    r.cancelled_at IS NULL AND r.earmark NOT IN ('pending', 'held')
), opening AS (
    -- cancelled ones stay here for the numbers that reversed applications name; only the 'opening' entry drops them
    SELECT o.id, o.number, o.open_paise, o.bill_date, o.created_at, o.cancelled_at, o.kind
    FROM   orders.opening_receivables o
    WHERE  o.tenant_id = sqlc.arg('tenant_id') AND o.customer_lead_id = sqlc.arg('customer_lead_id')
), entries (day, at, kind, document_kind, document_id, number, number_seq, reference, debit_paise, credit_paise, applied_paise, row_id) AS (
    SELECT ((i.issued_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('offset_minutes')::int))::date, i.issued_at,
           'invoice', 'invoice', i.id, i.number_display::text, 0::bigint, '', i.grand_total_paise, 0::bigint, 0::bigint, i.id
    FROM   inv i
    UNION ALL
    SELECT o.bill_date, o.created_at, CASE o.kind WHEN 'bounce_charge' THEN 'bounce_charge' ELSE 'opening' END, 'opening', o.id, o.number, 0, '',
           GREATEST(o.open_paise, 0), GREATEST(-o.open_paise, 0), 0, o.id
    FROM   opening o
    WHERE  o.cancelled_at IS NULL
    UNION ALL
    SELECT ((c.issued_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('offset_minutes')::int))::date, c.issued_at,
           c.number_kind::text, 'credit_note', c.id, c.number_display, 0, i.number_display,
           GREATEST(-c.amount_paise, 0), GREATEST(c.amount_paise, 0), 0, c.id
    FROM   inv i
    JOIN   orders.credit_notes c ON c.tenant_id = i.tenant_id AND c.invoice_id = i.id
    UNION ALL
    SELECT ((c.issued_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('offset_minutes')::int))::date, c.issued_at,
           c.number_kind::text, 'credit_note', c.id, c.number_display, 0, o.number,
           GREATEST(-c.amount_paise, 0), GREATEST(c.amount_paise, 0), 0, c.id
    FROM   opening o
    JOIN   orders.credit_notes c ON c.tenant_id = sqlc.arg('tenant_id') AND c.opening_receivable_id = o.id
    UNION ALL
    SELECT ((p.received_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('offset_minutes')::int))::date, p.received_at,
           CASE WHEN p.kind = 'cheque_return' AND p.reverses_payment_id IS NOT NULL THEN 'cheque_clearing_undone'
                WHEN p.kind IN ('refund', 'refund_reversal', 'cheque_return') THEN p.kind ELSE 'cheque_payment' END,
           'invoice', i.id, COALESCE(q.cheque_number, ''), 0, i.number_display,
           CASE WHEN p.kind IN ('refund', 'cheque_return') THEN p.amount_paise ELSE 0 END,
           CASE WHEN p.kind IN ('refund', 'cheque_return') THEN 0 ELSE p.amount_paise END, 0, p.id
    FROM   inv i
    JOIN   orders.payments p ON p.tenant_id = i.tenant_id AND p.order_id = i.order_id
    LEFT   JOIN orders.cheques q ON q.tenant_id = p.tenant_id AND q.id = p.cheque_id
    UNION ALL
    SELECT ((w.issued_at AT TIME ZONE 'UTC') + make_interval(mins => sqlc.arg('offset_minutes')::int))::date, w.issued_at,
           CASE WHEN w.reverses_id IS NULL THEN 'write_off' ELSE 'write_off_reversed' END,
           'invoice', i.id, '', w.number_seq, i.number_display,
           CASE WHEN w.reverses_id IS NULL THEN 0 ELSE w.amount_paise END,
           CASE WHEN w.reverses_id IS NULL THEN w.amount_paise ELSE 0 END, 0, w.id
    FROM   inv i
    JOIN   orders.write_offs w ON w.tenant_id = i.tenant_id AND w.order_id = i.order_id
    UNION ALL
    SELECT v.memo_received_on, v.recorded_at, 'bounce_charge', 'invoice', i.id, q.cheque_number, 0, i.number_display,
           v.customer_charge_paise, 0, 0, v.id
    FROM   inv i
    JOIN   orders.cheque_returns v ON v.tenant_id = i.tenant_id AND v.charged_order_id = i.order_id AND v.customer_charge_paise > 0
    JOIN   orders.cheques q ON q.tenant_id = v.tenant_id AND q.id = v.cheque_id
    UNION ALL
    SELECT r.received_on, r.created_at, 'receipt', 'receipt', r.id, '', r.number_seq, r.reference, 0, r.amount_paise, 0, r.id
    FROM   rec r
    UNION ALL
    SELECT f.paid_on, f.created_at,
           CASE WHEN f.reverses_id IS NULL THEN 'advance_refund' ELSE 'advance_refund_reversed' END,
           'receipt', r.id, '', r.number_seq, '',
           CASE WHEN f.reverses_id IS NULL THEN f.amount_paise ELSE 0 END,
           CASE WHEN f.reverses_id IS NULL THEN 0 ELSE f.amount_paise END, 0, f.id
    FROM   rec r
    JOIN   orders.advance_refunds f ON f.tenant_id = r.tenant_id AND f.receipt_id = r.id
    UNION ALL
    SELECT a.applied_on, a.created_at,
           CASE WHEN a.reverses_id IS NULL THEN 'application' ELSE 'application_reversed' END,
           a.source_kind::text, a.source_id,
           COALESCE(si.number_display, so.number, ''), COALESCE(sr.number_seq, 0),
           COALESCE(ti.number_display, t_open.number, ''), 0, 0, a.amount_paise, a.id
    FROM   orders.credit_applications a
    LEFT   JOIN inv si ON si.id = a.source_id
    LEFT   JOIN opening so ON so.id = a.source_id
    LEFT   JOIN orders.receipts sr ON sr.tenant_id = a.tenant_id AND sr.id = a.source_id
    LEFT   JOIN inv ti ON ti.id = a.target_id
    LEFT   JOIN opening t_open ON t_open.id = a.target_id
    WHERE  a.tenant_id = sqlc.arg('tenant_id') AND a.party_id = sqlc.arg('customer_lead_id')
), forward AS (
    SELECT COALESCE(SUM(e.debit_paise - e.credit_paise), 0)::bigint AS paise
    FROM   entries e WHERE e.day < sqlc.arg('from_day')::date
)
SELECT f.paise AS brought_forward_paise,
       COALESCE(e.day, sqlc.arg('from_day')::date)::date AS day,
       COALESCE(e.kind, '')::text           AS kind,
       COALESCE(e.document_kind, '')::text  AS document_kind,
       e.document_id,
       COALESCE(e.number, '')::text         AS number,
       COALESCE(e.number_seq, 0)::bigint    AS number_seq,
       COALESCE(e.reference, '')::text      AS reference,
       COALESCE(e.debit_paise, 0)::bigint   AS debit_paise,
       COALESCE(e.credit_paise, 0)::bigint  AS credit_paise,
       COALESCE(e.applied_paise, 0)::bigint AS applied_paise
FROM   forward f
LEFT   JOIN LATERAL (
    SELECT x.* FROM entries x
    WHERE  x.day BETWEEN sqlc.arg('from_day')::date AND sqlc.arg('to_day')::date
    ORDER  BY x.day, x.at, x.row_id
    LIMIT  sqlc.arg('row_limit')
) e ON true
ORDER  BY e.day, e.at, e.row_id;

-- name: ListCustomerStatementOpenBills :many
-- The customer's unpaid bills, oldest due first.
SELECT r.document_kind, r.document_id, r.invoice_number, r.issued_at, r.due_on, r.billed_paise, r.outstanding_paise
FROM   orders.receivables r
WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = sqlc.arg('customer_lead_id') AND r.outstanding_paise >= 1
ORDER  BY r.due_on, r.document_id
LIMIT  sqlc.arg('row_limit');
