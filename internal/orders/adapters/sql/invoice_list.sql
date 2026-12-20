-- The invoices list. Each statement walks one index in the sort's order, with every filter a catch-all arm
-- (planned custom). A row's outstanding and due date are the receivable's; the receivable opens a moment after
-- the invoice (orders.invoice_issued.v1), so an invoice with none yet owes its grand total.
-- The open/overdue statements start from the open receivables, so paid history is never walked.
-- An open or overdue list (paid = false) holds only invoices whose receivable is open, whichever statement reads it.
-- The cancelled statements start from the company's few cancellation notes and sort them, so no history is walked.

-- name: ListInvoicesDesc :many
SELECT i.id, i.number_display, i.issued_at, i.order_id, i.customer_lead_id, i.buyer_name, i.buyer_gstin, i.place_of_supply,
       i.subtotal_paise, i.cgst_paise, i.sgst_paise, i.igst_paise, i.round_off_paise, i.grand_total_paise,
       COALESCE(r.outstanding_paise, i.grand_total_paise)::bigint AS outstanding_paise,
       COALESCE(r.due_on, i.due_on)::date AS due_on,
       EXISTS (SELECT 1 FROM orders.credit_notes c
               WHERE c.tenant_id = i.tenant_id AND c.invoice_id = i.id AND c.number_kind = 'cancellation_note') AS cancelled
FROM   orders.invoices i
LEFT JOIN orders.receivables r ON r.tenant_id = i.tenant_id AND r.document_kind = 'invoice' AND r.document_id = i.id
WHERE  i.tenant_id = sqlc.arg('tenant_id')
AND    (NOT sqlc.arg('restrict_leads')::boolean OR i.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR i.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR i.number_seq = sqlc.narg('number_seq')::bigint)
AND    (sqlc.arg('number')::text = '' OR upper(i.number_display) = upper(sqlc.arg('number')::text))
AND    (sqlc.narg('issued_from')::timestamptz IS NULL OR i.issued_at >= sqlc.narg('issued_from')::timestamptz)
AND    (sqlc.narg('issued_to')::timestamptz   IS NULL OR i.issued_at < sqlc.narg('issued_to')::timestamptz)
AND    (sqlc.narg('due_from')::date IS NULL OR COALESCE(r.due_on, i.due_on) >= sqlc.narg('due_from')::date)
AND    (sqlc.narg('due_to')::date   IS NULL OR COALESCE(r.due_on, i.due_on) <= sqlc.narg('due_to')::date)
AND    (sqlc.narg('paid')::boolean IS NULL
        OR ((r.document_id IS NOT NULL OR sqlc.narg('paid')::boolean)
            AND (COALESCE(r.outstanding_paise, i.grand_total_paise) <= 0) = sqlc.narg('paid')::boolean))
AND    (sqlc.narg('cancelled')::boolean IS NULL
        OR EXISTS (SELECT 1 FROM orders.credit_notes c
                   WHERE c.tenant_id = i.tenant_id AND c.invoice_id = i.id AND c.number_kind = 'cancellation_note') = sqlc.narg('cancelled')::boolean)
AND    (i.issued_at, i.id) < (sqlc.arg('cursor_issued_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY i.issued_at DESC, i.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListInvoicesAsc :many
SELECT i.id, i.number_display, i.issued_at, i.order_id, i.customer_lead_id, i.buyer_name, i.buyer_gstin, i.place_of_supply,
       i.subtotal_paise, i.cgst_paise, i.sgst_paise, i.igst_paise, i.round_off_paise, i.grand_total_paise,
       COALESCE(r.outstanding_paise, i.grand_total_paise)::bigint AS outstanding_paise,
       COALESCE(r.due_on, i.due_on)::date AS due_on,
       EXISTS (SELECT 1 FROM orders.credit_notes c
               WHERE c.tenant_id = i.tenant_id AND c.invoice_id = i.id AND c.number_kind = 'cancellation_note') AS cancelled
FROM   orders.invoices i
LEFT JOIN orders.receivables r ON r.tenant_id = i.tenant_id AND r.document_kind = 'invoice' AND r.document_id = i.id
WHERE  i.tenant_id = sqlc.arg('tenant_id')
AND    (NOT sqlc.arg('restrict_leads')::boolean OR i.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR i.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR i.number_seq = sqlc.narg('number_seq')::bigint)
AND    (sqlc.arg('number')::text = '' OR upper(i.number_display) = upper(sqlc.arg('number')::text))
AND    (sqlc.narg('issued_from')::timestamptz IS NULL OR i.issued_at >= sqlc.narg('issued_from')::timestamptz)
AND    (sqlc.narg('issued_to')::timestamptz   IS NULL OR i.issued_at < sqlc.narg('issued_to')::timestamptz)
AND    (sqlc.narg('due_from')::date IS NULL OR COALESCE(r.due_on, i.due_on) >= sqlc.narg('due_from')::date)
AND    (sqlc.narg('due_to')::date   IS NULL OR COALESCE(r.due_on, i.due_on) <= sqlc.narg('due_to')::date)
AND    (sqlc.narg('paid')::boolean IS NULL
        OR ((r.document_id IS NOT NULL OR sqlc.narg('paid')::boolean)
            AND (COALESCE(r.outstanding_paise, i.grand_total_paise) <= 0) = sqlc.narg('paid')::boolean))
AND    (sqlc.narg('cancelled')::boolean IS NULL
        OR EXISTS (SELECT 1 FROM orders.credit_notes c
                   WHERE c.tenant_id = i.tenant_id AND c.invoice_id = i.id AND c.number_kind = 'cancellation_note') = sqlc.narg('cancelled')::boolean)
AND    (i.issued_at, i.id) > (sqlc.arg('cursor_issued_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY i.issued_at ASC, i.id ASC
LIMIT  sqlc.arg('row_limit');

-- name: ListOpenInvoicesDesc :many
SELECT i.id, i.number_display, i.issued_at, i.order_id, i.customer_lead_id, i.buyer_name, i.buyer_gstin, i.place_of_supply,
       i.subtotal_paise, i.cgst_paise, i.sgst_paise, i.igst_paise, i.round_off_paise, i.grand_total_paise,
       r.outstanding_paise, r.due_on, false AS cancelled
FROM   orders.receivables r
JOIN   orders.invoices i ON i.tenant_id = r.tenant_id AND i.id = r.document_id
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.document_kind = 'invoice'
AND    r.outstanding_paise >= 1
AND    r.outstanding_paise <= 9223372036854775807 -- do not remove; names the partial index idx_orders_receivables_tenant_issued
AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('issued_from')::timestamptz IS NULL OR r.issued_at >= sqlc.narg('issued_from')::timestamptz)
AND    (sqlc.narg('issued_to')::timestamptz   IS NULL OR r.issued_at < sqlc.narg('issued_to')::timestamptz)
AND    (sqlc.narg('due_from')::date IS NULL OR r.due_on >= sqlc.narg('due_from')::date)
AND    (sqlc.narg('due_to')::date   IS NULL OR r.due_on <= sqlc.narg('due_to')::date)
AND    NOT EXISTS (SELECT 1 FROM orders.credit_notes c
                   WHERE c.tenant_id = r.tenant_id AND c.invoice_id = r.document_id AND c.number_kind = 'cancellation_note')
AND    (r.issued_at, r.document_id) < (sqlc.arg('cursor_issued_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY r.issued_at DESC, r.document_id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListOpenInvoicesAsc :many
SELECT i.id, i.number_display, i.issued_at, i.order_id, i.customer_lead_id, i.buyer_name, i.buyer_gstin, i.place_of_supply,
       i.subtotal_paise, i.cgst_paise, i.sgst_paise, i.igst_paise, i.round_off_paise, i.grand_total_paise,
       r.outstanding_paise, r.due_on, false AS cancelled
FROM   orders.receivables r
JOIN   orders.invoices i ON i.tenant_id = r.tenant_id AND i.id = r.document_id
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.document_kind = 'invoice'
AND    r.outstanding_paise >= 1
AND    r.outstanding_paise <= 9223372036854775807 -- do not remove; names the partial index idx_orders_receivables_tenant_issued
AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('issued_from')::timestamptz IS NULL OR r.issued_at >= sqlc.narg('issued_from')::timestamptz)
AND    (sqlc.narg('issued_to')::timestamptz   IS NULL OR r.issued_at < sqlc.narg('issued_to')::timestamptz)
AND    (sqlc.narg('due_from')::date IS NULL OR r.due_on >= sqlc.narg('due_from')::date)
AND    (sqlc.narg('due_to')::date   IS NULL OR r.due_on <= sqlc.narg('due_to')::date)
AND    NOT EXISTS (SELECT 1 FROM orders.credit_notes c
                   WHERE c.tenant_id = r.tenant_id AND c.invoice_id = r.document_id AND c.number_kind = 'cancellation_note')
AND    (r.issued_at, r.document_id) > (sqlc.arg('cursor_issued_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY r.issued_at ASC, r.document_id ASC
LIMIT  sqlc.arg('row_limit');

-- name: ListCancelledInvoicesDesc :many
SELECT i.id, i.number_display, i.issued_at, i.order_id, i.customer_lead_id, i.buyer_name, i.buyer_gstin, i.place_of_supply,
       i.subtotal_paise, i.cgst_paise, i.sgst_paise, i.igst_paise, i.round_off_paise, i.grand_total_paise,
       COALESCE(r.outstanding_paise, i.grand_total_paise)::bigint AS outstanding_paise,
       COALESCE(r.due_on, i.due_on)::date AS due_on,
       true AS cancelled
FROM   orders.credit_notes c
JOIN   orders.invoices i ON i.tenant_id = c.tenant_id AND i.id = c.invoice_id
LEFT JOIN orders.receivables r ON r.tenant_id = i.tenant_id AND r.document_kind = 'invoice' AND r.document_id = i.id
WHERE  c.tenant_id = sqlc.arg('tenant_id')
AND    c.number_kind = 'cancellation_note'
AND    i.tenant_id = sqlc.arg('tenant_id')
AND    (NOT sqlc.arg('restrict_leads')::boolean OR i.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR i.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('issued_from')::timestamptz IS NULL OR i.issued_at >= sqlc.narg('issued_from')::timestamptz)
AND    (sqlc.narg('issued_to')::timestamptz   IS NULL OR i.issued_at < sqlc.narg('issued_to')::timestamptz)
AND    (i.issued_at, i.id) < (sqlc.arg('cursor_issued_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY i.issued_at DESC, i.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListCancelledInvoicesAsc :many
SELECT i.id, i.number_display, i.issued_at, i.order_id, i.customer_lead_id, i.buyer_name, i.buyer_gstin, i.place_of_supply,
       i.subtotal_paise, i.cgst_paise, i.sgst_paise, i.igst_paise, i.round_off_paise, i.grand_total_paise,
       COALESCE(r.outstanding_paise, i.grand_total_paise)::bigint AS outstanding_paise,
       COALESCE(r.due_on, i.due_on)::date AS due_on,
       true AS cancelled
FROM   orders.credit_notes c
JOIN   orders.invoices i ON i.tenant_id = c.tenant_id AND i.id = c.invoice_id
LEFT JOIN orders.receivables r ON r.tenant_id = i.tenant_id AND r.document_kind = 'invoice' AND r.document_id = i.id
WHERE  c.tenant_id = sqlc.arg('tenant_id')
AND    c.number_kind = 'cancellation_note'
AND    i.tenant_id = sqlc.arg('tenant_id')
AND    (NOT sqlc.arg('restrict_leads')::boolean OR i.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR i.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('issued_from')::timestamptz IS NULL OR i.issued_at >= sqlc.narg('issued_from')::timestamptz)
AND    (sqlc.narg('issued_to')::timestamptz   IS NULL OR i.issued_at < sqlc.narg('issued_to')::timestamptz)
AND    (i.issued_at, i.id) > (sqlc.arg('cursor_issued_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY i.issued_at ASC, i.id ASC
LIMIT  sqlc.arg('row_limit');
