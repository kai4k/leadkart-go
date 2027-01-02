-- The registers and returns (ADR 0094 reports). Each source walks its (tenant_id, issued_at, id) index
-- forward inside the period, resuming after (after_at, after_id); the filters are catch-all arms (planned custom).

-- name: ListSalesRegisterInvoices :many
SELECT i.id, i.order_id, i.number_display, i.issued_at, i.customer_lead_id, i.buyer_name, i.buyer_gstin,
       i.place_of_supply, o.seller_membership_id, i.subtotal_paise, i.cgst_paise, i.sgst_paise, i.igst_paise,
       i.round_off_paise, i.grand_total_paise
FROM   orders.invoices i
JOIN   orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
WHERE  i.tenant_id = sqlc.arg('tenant_id')
AND    i.issued_at >= sqlc.arg('period_start')::timestamptz AND i.issued_at < sqlc.arg('period_end')::timestamptz
AND    (i.issued_at, i.id) > (sqlc.arg('after_at')::timestamptz, sqlc.arg('after_id')::uuid)
AND    (NOT sqlc.arg('restrict_leads')::boolean OR i.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR i.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('seller_id')::uuid IS NULL OR o.seller_membership_id = sqlc.narg('seller_id')::uuid)
AND    (sqlc.narg('place_of_supply')::text IS NULL OR i.place_of_supply = sqlc.narg('place_of_supply')::text)
AND    (sqlc.narg('registered')::boolean IS NULL OR (i.buyer_gstin <> '') = sqlc.narg('registered')::boolean)
ORDER  BY i.issued_at, i.id
LIMIT  sqlc.arg('row_limit');

-- name: ListSalesRegisterNotes :many
SELECT c.id, i.order_id, c.number_kind, c.number_display, c.issued_at, coalesce(i.customer_lead_id, ob.customer_lead_id)::uuid AS customer_lead_id,
       coalesce(i.buyer_name, c.buyer->>'name')::text AS buyer_name, coalesce(i.buyer_gstin, c.buyer->>'gstin')::text AS buyer_gstin,
       coalesce(i.place_of_supply, c.buyer->>'state_code')::text AS place_of_supply, o.seller_membership_id, c.taxable_value_paise, c.cgst_paise, c.sgst_paise, c.igst_paise,
       c.round_off_paise, c.amount_paise
FROM   orders.credit_notes c
LEFT   JOIN orders.invoices i ON i.tenant_id = c.tenant_id AND i.id = c.invoice_id
LEFT   JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
LEFT   JOIN orders.opening_receivables ob ON ob.tenant_id = c.tenant_id AND ob.id = c.opening_receivable_id
WHERE  c.tenant_id = sqlc.arg('tenant_id')
AND    c.issued_at >= sqlc.arg('period_start')::timestamptz AND c.issued_at < sqlc.arg('period_end')::timestamptz
AND    (c.issued_at, c.id) > (sqlc.arg('after_at')::timestamptz, sqlc.arg('after_id')::uuid)
AND    (NOT sqlc.arg('restrict_leads')::boolean OR coalesce(i.customer_lead_id, ob.customer_lead_id) = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR coalesce(i.customer_lead_id, ob.customer_lead_id) = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('seller_id')::uuid IS NULL OR o.seller_membership_id = sqlc.narg('seller_id')::uuid)
AND    (sqlc.narg('place_of_supply')::text IS NULL OR coalesce(i.place_of_supply, c.buyer->>'state_code')::text = sqlc.narg('place_of_supply')::text)
AND    (sqlc.narg('registered')::boolean IS NULL OR (coalesce(i.buyer_gstin, c.buyer->>'gstin')::text <> '') = sqlc.narg('registered')::boolean)
ORDER  BY c.issued_at, c.id
LIMIT  sqlc.arg('row_limit');

-- name: CountSalesRegisterCapped :one
SELECT (SELECT count(*) FROM (
            SELECT 1 FROM orders.invoices i
            JOIN   orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
            WHERE  sqlc.arg('with_invoices')::boolean AND i.tenant_id = sqlc.arg('tenant_id')
            AND    i.issued_at >= sqlc.arg('period_start')::timestamptz AND i.issued_at < sqlc.arg('period_end')::timestamptz
            AND    (NOT sqlc.arg('restrict_leads')::boolean OR i.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
            AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR i.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
            AND    (sqlc.narg('seller_id')::uuid IS NULL OR o.seller_membership_id = sqlc.narg('seller_id')::uuid)
            AND    (sqlc.narg('place_of_supply')::text IS NULL OR i.place_of_supply = sqlc.narg('place_of_supply')::text)
            AND    (sqlc.narg('registered')::boolean IS NULL OR (i.buyer_gstin <> '') = sqlc.narg('registered')::boolean)
            LIMIT  sqlc.arg('row_cap')) invoices)
     + (SELECT count(*) FROM (
            SELECT 1 FROM orders.credit_notes c
            LEFT   JOIN orders.invoices i ON i.tenant_id = c.tenant_id AND i.id = c.invoice_id
            LEFT   JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
            LEFT   JOIN orders.opening_receivables ob ON ob.tenant_id = c.tenant_id AND ob.id = c.opening_receivable_id
            WHERE  sqlc.arg('with_notes')::boolean AND c.tenant_id = sqlc.arg('tenant_id')
            AND    c.issued_at >= sqlc.arg('period_start')::timestamptz AND c.issued_at < sqlc.arg('period_end')::timestamptz
            AND    (NOT sqlc.arg('restrict_leads')::boolean OR coalesce(i.customer_lead_id, ob.customer_lead_id) = ANY(sqlc.arg('lead_ids')::uuid[]))
            AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR coalesce(i.customer_lead_id, ob.customer_lead_id) = sqlc.narg('customer_lead_id')::uuid)
            AND    (sqlc.narg('seller_id')::uuid IS NULL OR o.seller_membership_id = sqlc.narg('seller_id')::uuid)
            AND    (sqlc.narg('place_of_supply')::text IS NULL OR coalesce(i.place_of_supply, c.buyer->>'state_code')::text = sqlc.narg('place_of_supply')::text)
            AND    (sqlc.narg('registered')::boolean IS NULL OR (coalesce(i.buyer_gstin, c.buyer->>'gstin')::text <> '') = sqlc.narg('registered')::boolean)
            LIMIT  sqlc.arg('row_cap')) notes) AS row_count;

-- The GSTR-1 sources: the period's tax lines, note lines and document series, by the issued indexes.

-- name: ListGSTInvoiceLines :many
SELECT i.id, i.number_display, i.issued_at, i.buyer_gstin, i.buyer_name, i.place_of_supply, i.company_state_code,
       i.grand_total_paise,
       (l.tax->>'hsn_code')::text AS hsn, (l.tax->>'uqc')::text AS uqc, (l.tax->>'quantity')::bigint AS quantity,
       (l.tax->>'gst_rate_bps')::bigint AS rate_bps, (l.tax->>'taxable_value_paise')::bigint AS taxable_paise,
       (l.tax->>'cgst_paise')::bigint AS cgst_paise, (l.tax->>'sgst_paise')::bigint AS sgst_paise,
       (l.tax->>'igst_paise')::bigint AS igst_paise
FROM   orders.invoices i
CROSS  JOIN LATERAL jsonb_array_elements(i.tax_lines) AS l(tax)
WHERE  i.tenant_id = sqlc.arg('tenant_id')
AND    i.issued_at >= sqlc.arg('period_start')::timestamptz AND i.issued_at < sqlc.arg('period_end')::timestamptz
ORDER  BY i.issued_at, i.id
LIMIT  sqlc.arg('row_limit');

-- name: ListGSTNoteLines :many
SELECT c.id, c.number_display, c.issued_at, c.amount_paise,
       -- an opening bill's date is a day: noon keeps it that day in any business zone
       coalesce(i.number_display, ob.number)::text AS original_number,
       coalesce(i.issued_at, (ob.bill_date + time '12:00') AT TIME ZONE 'UTC')::timestamptz AS invoice_issued_at,
       coalesce(i.grand_total_paise, ob.bill_amount_paise, ob.open_paise)::bigint AS grand_total_paise,
       coalesce(i.buyer_gstin, c.buyer->>'gstin')::text AS buyer_gstin, coalesce(i.buyer_name, c.buyer->>'name')::text AS buyer_name,
       coalesce(i.place_of_supply, c.buyer->>'state_code')::text AS place_of_supply, coalesce(i.company_state_code, left(c.seller->>'gstin', 2))::text AS company_state_code,
       (l.line->>'hsn_code')::text AS hsn, (l.line->>'gst_rate_bps')::bigint AS rate_bps,
       (l.line->>'taxable_value_paise')::bigint AS taxable_paise, (l.line->>'cgst_paise')::bigint AS cgst_paise,
       (l.line->>'sgst_paise')::bigint AS sgst_paise, (l.line->>'igst_paise')::bigint AS igst_paise,
       coalesce((l.line->>'units')::bigint, 0)::bigint AS units, (c.reverses_credit_note_id IS NOT NULL)::boolean AS debit
FROM   orders.credit_notes c
LEFT   JOIN orders.invoices i ON i.tenant_id = c.tenant_id AND i.id = c.invoice_id
LEFT   JOIN orders.opening_receivables ob ON ob.tenant_id = c.tenant_id AND ob.id = c.opening_receivable_id
CROSS  JOIN LATERAL jsonb_array_elements(c.lines) AS l(line)
WHERE  c.tenant_id = sqlc.arg('tenant_id')
AND    c.issued_at >= sqlc.arg('period_start')::timestamptz AND c.issued_at < sqlc.arg('period_end')::timestamptz
ORDER  BY c.issued_at, c.id
LIMIT  sqlc.arg('row_limit');

-- name: ListDocSeries :many
SELECT number_kind, number_financial_year,
       (array_agg(number_display ORDER BY number_seq))[1]::text AS first_number,
       (array_agg(number_display ORDER BY number_seq DESC))[1]::text AS last_number,
       count(*) AS total
FROM (
    SELECT i.number_kind, i.number_financial_year, i.number_seq, i.number_display
    FROM   orders.invoices i
    WHERE  i.tenant_id = sqlc.arg('tenant_id')
    AND    i.issued_at >= sqlc.arg('period_start')::timestamptz AND i.issued_at < sqlc.arg('period_end')::timestamptz
    UNION ALL
    SELECT c.number_kind, c.number_financial_year, c.number_seq, c.number_display
    FROM   orders.credit_notes c
    WHERE  c.tenant_id = sqlc.arg('tenant_id')
    AND    c.issued_at >= sqlc.arg('period_start')::timestamptz AND c.issued_at < sqlc.arg('period_end')::timestamptz
) documents
GROUP  BY number_kind, number_financial_year;

-- name: ListGSTSellerGSTINs :many
SELECT i.seller_gstin::text AS seller_gstin
FROM   orders.invoices i
WHERE  i.tenant_id = sqlc.arg('tenant_id')
AND    i.issued_at >= sqlc.arg('period_start')::timestamptz AND i.issued_at < sqlc.arg('period_end')::timestamptz
UNION
SELECT (c.seller->>'gstin')::text
FROM   orders.credit_notes c
WHERE  c.tenant_id = sqlc.arg('tenant_id') AND c.opening_receivable_id IS NOT NULL
AND    c.issued_at >= sqlc.arg('period_start')::timestamptz AND c.issued_at < sqlc.arg('period_end')::timestamptz
ORDER  BY seller_gstin;

-- name: ListReportInvoices :many
SELECT i.id, i.order_id, i.number_display, i.issued_at, i.customer_lead_id, i.buyer_name, i.buyer,
       i.place_of_supply, i.company_state_code, i.line_items, o.seller_membership_id,
       EXISTS (SELECT 1 FROM orders.credit_notes x WHERE x.tenant_id = i.tenant_id AND x.invoice_id = i.id
               AND x.number_kind = 'cancellation_note') AS cancelled
FROM   orders.invoices i
JOIN   orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
WHERE  i.tenant_id = sqlc.arg('tenant_id')
AND    i.issued_at >= sqlc.arg('period_start')::timestamptz AND i.issued_at < sqlc.arg('period_end')::timestamptz
AND    (NOT sqlc.arg('restrict_leads')::boolean OR i.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR i.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('seller_id')::uuid IS NULL OR o.seller_membership_id = sqlc.narg('seller_id')::uuid)
AND    (NOT sqlc.arg('scheduled_only')::boolean OR jsonb_path_exists(i.line_items, '$[*].schedule'))
ORDER  BY i.issued_at, i.id
LIMIT  sqlc.arg('row_limit');

-- name: ListReportNotes :many
SELECT c.id, i.order_id, c.number_kind, c.number_display, c.issued_at, c.lines, coalesce(i.customer_lead_id, ob.customer_lead_id)::uuid AS customer_lead_id,
       coalesce(i.buyer_name, c.buyer->>'name')::text AS buyer_name, coalesce(i.buyer, c.buyer)::jsonb AS buyer,
       coalesce(i.company_state_code, left(c.seller->>'gstin', 2))::text AS company_state_code, coalesce(i.place_of_supply, c.buyer->>'state_code')::text AS place_of_supply,
       coalesce(i.line_items, '[]')::jsonb AS line_items, o.seller_membership_id,
       coalesce(r.lines, '[]')::jsonb AS reversed_lines
FROM   orders.credit_notes c
LEFT   JOIN orders.credit_notes r ON r.tenant_id = c.tenant_id AND r.id = c.reverses_credit_note_id
LEFT   JOIN orders.invoices i ON i.tenant_id = c.tenant_id AND i.id = c.invoice_id
LEFT   JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
LEFT   JOIN orders.opening_receivables ob ON ob.tenant_id = c.tenant_id AND ob.id = c.opening_receivable_id
WHERE  c.tenant_id = sqlc.arg('tenant_id')
AND    c.issued_at >= sqlc.arg('period_start')::timestamptz AND c.issued_at < sqlc.arg('period_end')::timestamptz
AND    (NOT sqlc.arg('restrict_leads')::boolean OR coalesce(i.customer_lead_id, ob.customer_lead_id) = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR coalesce(i.customer_lead_id, ob.customer_lead_id) = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('seller_id')::uuid IS NULL OR o.seller_membership_id = sqlc.narg('seller_id')::uuid)
ORDER  BY c.issued_at, c.id
LIMIT  sqlc.arg('row_limit');

-- name: ListReportCollections :many
SELECT id, number_key, received_on, customer_lead_id, method, amount_paise, on_account_paise, refunded_paise,
       order_id, created_by_membership_id
FROM   orders.receipts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    received_on >= sqlc.arg('from_day')::date AND received_on <= sqlc.arg('to_day')::date
AND    method <> 'order_transfer' AND cancelled_at IS NULL
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
ORDER  BY received_on, id
LIMIT  sqlc.arg('row_limit');

-- name: ListReportApprovals :many
SELECT a.id, a.kind, a.created_at, a.customer_lead_id, a.order_id, i.number_display AS invoice_number,
       a.subject_ref, a.requested_value, a.created_by_membership_id, a.decided_by_membership_id, a.state,
       w.amount_paise AS written_off_paise
FROM   orders.approval_requests a
LEFT   JOIN orders.invoices i ON i.tenant_id = a.tenant_id AND i.id = a.invoice_id
LEFT   JOIN orders.write_offs w ON w.tenant_id = a.tenant_id AND w.id = a.write_off_id
       AND NOT EXISTS (SELECT 1 FROM orders.write_offs r WHERE r.tenant_id = w.tenant_id AND r.reverses_id = w.id)
WHERE  a.tenant_id = sqlc.arg('tenant_id')
AND    a.created_at >= sqlc.arg('period_start')::timestamptz AND a.created_at < sqlc.arg('period_end')::timestamptz
AND    (NOT sqlc.arg('restrict_leads')::boolean OR a.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR a.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
ORDER  BY a.created_at, a.id
LIMIT  sqlc.arg('row_limit');

-- name: ListReportChequeBounces :many
SELECT r.id, c.customer_lead_id, c.cheque_number, c.drawee_bank, c.amount_paise, r.presentation, r.memo_received_on,
       r.reason, r.s138_eligible, r.notice_sent_on, r.notice_served_on, r.settled_on, r.complaint_filed_on
FROM   orders.cheque_returns r
JOIN   orders.cheques c ON c.tenant_id = r.tenant_id AND c.id = r.cheque_id
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.memo_received_on >= sqlc.arg('from_day')::date AND r.memo_received_on <= sqlc.arg('to_day')::date
AND    (NOT sqlc.arg('restrict_leads')::boolean OR c.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR c.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
ORDER  BY r.memo_received_on, r.id
LIMIT  sqlc.arg('row_limit');

-- name: ListReportSchemeNames :many
SELECT id, name FROM orders.schemes WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::uuid[]);
