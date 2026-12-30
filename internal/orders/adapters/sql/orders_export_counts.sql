-- The export accept's capped row counts: each list's own predicate (orders.sql ListOrdersPage, receivables_list.sql
-- ListReceivablesPage, customer_accounts.sql ListCustomerAccountsPage) without the cursor, counting at most row_cap
-- rows. A predicate changed there changes here (TestOrdersExports_SameFiltersAsTheList). No ORDER BY: a count needs
-- none, and without one the planner never sorts to reach the cap.

-- name: CountOrdersCapped :one
SELECT count(*) FROM (
    SELECT 1
    FROM   orders.orders
    WHERE  tenant_id = sqlc.arg('tenant_id')
    AND    (sqlc.arg('state')::text = '' OR state = sqlc.arg('state'))
    AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR state = ANY(sqlc.arg('states')::text[]))
    AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id'))
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    AND    (sqlc.arg('stock_short')::boolean IS FALSE OR stock_state = 'short')
    AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR created_at >= sqlc.narg('placed_from'))
    AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR created_at < sqlc.narg('placed_to'))
    AND    (sqlc.narg('amount_min')::bigint IS NULL OR grand_total_paise >= sqlc.narg('amount_min')::bigint)
    AND    (sqlc.narg('amount_max')::bigint IS NULL OR grand_total_paise <= sqlc.narg('amount_max')::bigint)
    AND    (NOT sqlc.arg('invoiced')::boolean OR invoice_id IS NOT NULL)
    AND    (NOT sqlc.arg('dispatched')::boolean OR dispatched_at IS NOT NULL)
    AND    (sqlc.narg('number_seq')::bigint IS NULL OR number_seq = sqlc.narg('number_seq')::bigint)
    LIMIT  sqlc.arg('row_cap')) capped;

-- name: CountReceivablesCapped :one
SELECT count(*) FROM (
    SELECT 1
    FROM   orders.receivables r
    WHERE  r.tenant_id         = sqlc.arg('tenant_id')
    AND    r.outstanding_paise >= 1
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
    AND    (sqlc.narg('due_from')::date IS NULL OR r.due_on >= sqlc.narg('due_from')::date)
    AND    (sqlc.narg('due_to')::date   IS NULL OR r.due_on <= sqlc.narg('due_to')::date)
    AND    (NOT sqlc.arg('missing_bill_number')::boolean
            OR (r.document_kind = 'opening' AND r.invoice_number = ''
                AND (SELECT o.kind FROM orders.opening_receivables o
                     WHERE o.id = r.opening_receivable_id AND o.tenant_id = r.tenant_id) <> 'difference'))
    AND    (sqlc.narg('issued_from')::timestamptz IS NULL OR r.issued_at >= sqlc.narg('issued_from')::timestamptz)
    AND    (sqlc.narg('issued_to')::timestamptz   IS NULL OR r.issued_at < sqlc.narg('issued_to')::timestamptz)
    AND    (sqlc.narg('outstanding_min')::bigint IS NULL OR r.outstanding_paise >= sqlc.narg('outstanding_min')::bigint)
    AND    (sqlc.narg('outstanding_max')::bigint IS NULL OR r.outstanding_paise <= sqlc.narg('outstanding_max')::bigint)
    AND    (NOT sqlc.arg('cheque_in_hand')::boolean OR r.in_cheques_paise > 0)
    AND    (sqlc.arg('number_prefix')::text = '' OR starts_with(upper(r.invoice_number), upper(sqlc.arg('number_prefix')::text)))
    LIMIT  sqlc.arg('row_cap')) capped;

-- name: CountCustomerAccountsCapped :one
WITH open AS (
    SELECT r.customer_lead_id,
           SUM(r.outstanding_paise)::bigint AS open_paise,
           COALESCE(SUM(r.outstanding_paise) FILTER (WHERE r.due_on < sqlc.arg('overdue_before')::date), 0)::bigint AS overdue_paise
    FROM   orders.receivables r
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    r.outstanding_paise >= 1
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    GROUP  BY r.customer_lead_id
), customers AS (
    SELECT o.customer_lead_id FROM open o
    UNION
    SELECT v.customer_lead_id
    FROM   orders.receivables v
    WHERE  v.tenant_id = sqlc.arg('tenant_id')
    AND    v.outstanding_paise < 0
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR v.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    UNION
    SELECT c.customer_lead_id
    FROM   orders.receipts c
    WHERE  c.tenant_id = sqlc.arg('tenant_id')
    AND    c.on_account_paise > 0 AND c.cancelled_at IS NULL AND c.earmark NOT IN ('pending', 'held')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR c.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    UNION
    SELECT a.customer_lead_id
    FROM   orders.customer_accounts a
    WHERE  a.tenant_id = sqlc.arg('tenant_id')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR a.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
)
SELECT count(*) FROM (
    SELECT 1
    FROM   customers c
    LEFT   JOIN open o ON o.customer_lead_id = c.customer_lead_id
    LEFT   JOIN orders.customer_accounts a ON a.tenant_id = sqlc.arg('tenant_id') AND a.customer_lead_id = c.customer_lead_id
    WHERE  (sqlc.narg('hold')::text IS NULL OR COALESCE(a.hold, 'auto') = sqlc.narg('hold')::text)
    AND    (NOT COALESCE(sqlc.narg('has_overdue')::boolean, false) OR COALESCE(o.overdue_paise, 0) > 0)
    AND    (NOT COALESCE(sqlc.narg('over_limit')::boolean, false)
            OR CASE WHEN COALESCE(a.limit_paise, sqlc.narg('default_limit_paise')::bigint) > 0
                     AND o.open_paise > COALESCE(a.limit_paise, sqlc.narg('default_limit_paise')::bigint)
                    THEN o.open_paise - orders.customer_credit_to_apply_paise(sqlc.arg('tenant_id'), c.customer_lead_id)
                         > COALESCE(a.limit_paise, sqlc.narg('default_limit_paise')::bigint)
                    ELSE false END)
    LIMIT  sqlc.arg('row_cap')) capped;

-- The invoices list has three statement shapes (invoice_list.sql), and each is counted from the same start.

-- name: CountInvoicesCapped :one
SELECT count(*) FROM (
    SELECT 1
    FROM   orders.invoices i
    LEFT   JOIN orders.receivables r ON r.tenant_id = i.tenant_id AND r.document_kind = 'invoice' AND r.document_id = i.id
    WHERE  i.tenant_id = sqlc.arg('tenant_id')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR i.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR i.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
    AND    (sqlc.narg('issued_from')::timestamptz IS NULL OR i.issued_at >= sqlc.narg('issued_from')::timestamptz)
    AND    (sqlc.narg('issued_to')::timestamptz   IS NULL OR i.issued_at < sqlc.narg('issued_to')::timestamptz)
    AND    (sqlc.narg('number_seq')::bigint IS NULL OR i.number_seq = sqlc.narg('number_seq')::bigint)
    AND    (sqlc.arg('number')::text = '' OR upper(i.number_display) = upper(sqlc.arg('number')::text))
    AND    (sqlc.narg('due_from')::date IS NULL OR COALESCE(r.due_on, i.due_on) >= sqlc.narg('due_from')::date)
    AND    (sqlc.narg('due_to')::date   IS NULL OR COALESCE(r.due_on, i.due_on) <= sqlc.narg('due_to')::date)
    AND    (sqlc.narg('paid')::boolean IS NULL
            OR ((r.document_id IS NOT NULL OR sqlc.narg('paid')::boolean)
                AND (COALESCE(r.outstanding_paise, i.grand_total_paise) <= 0) = sqlc.narg('paid')::boolean))
    AND    (sqlc.narg('cancelled')::boolean IS NULL
            OR EXISTS (SELECT 1 FROM orders.credit_notes c
                   WHERE c.tenant_id = i.tenant_id AND c.invoice_id = i.id AND c.number_kind = 'cancellation_note') = sqlc.narg('cancelled')::boolean)
    LIMIT  sqlc.arg('row_cap')) capped;

-- name: CountOpenInvoicesCapped :one
SELECT count(*) FROM (
    SELECT 1
    FROM   orders.receivables r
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
    LIMIT  sqlc.arg('row_cap')) capped;

-- name: CountCancelledInvoicesCapped :one
SELECT count(*) FROM (
    SELECT 1
    FROM   orders.credit_notes c
    JOIN   orders.invoices i ON i.tenant_id = c.tenant_id AND i.id = c.invoice_id
    WHERE  c.tenant_id = sqlc.arg('tenant_id')
    AND    c.number_kind = 'cancellation_note'
    AND    i.tenant_id = sqlc.arg('tenant_id')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR i.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR i.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
    AND    (sqlc.narg('issued_from')::timestamptz IS NULL OR i.issued_at >= sqlc.narg('issued_from')::timestamptz)
    AND    (sqlc.narg('issued_to')::timestamptz   IS NULL OR i.issued_at < sqlc.narg('issued_to')::timestamptz)
    LIMIT  sqlc.arg('row_cap')) capped;

-- name: CountQuotationsCapped :one
SELECT count(*) FROM (
    SELECT 1
    FROM   orders.quotations q
    WHERE  q.tenant_id = sqlc.arg('tenant_id')
    AND    (sqlc.arg('state')::text = '' OR q.state = sqlc.arg('state'))
    AND    (cardinality(sqlc.arg('states')::text[]) = 0 OR q.state = ANY(sqlc.arg('states')::text[]))
    AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR q.customer_lead_id = sqlc.narg('customer_lead_id'))
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR q.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    AND    (sqlc.narg('placed_from')::timestamptz IS NULL OR q.created_at >= sqlc.narg('placed_from'))
    AND    (sqlc.narg('placed_to')::timestamptz IS NULL OR q.created_at < sqlc.narg('placed_to'))
    AND    (sqlc.narg('amount_min')::bigint IS NULL OR q.grand_total_paise >= sqlc.narg('amount_min')::bigint)
    AND    (sqlc.narg('amount_max')::bigint IS NULL OR q.grand_total_paise <= sqlc.narg('amount_max')::bigint)
    AND    (sqlc.narg('number_seq')::bigint IS NULL OR q.number_seq = sqlc.narg('number_seq')::bigint)
    AND    (NOT sqlc.arg('needs_approval')::boolean OR EXISTS (SELECT 1 FROM orders.approval_requests a
                WHERE a.tenant_id = q.tenant_id AND a.quotation_id = q.id AND a.state = 'pending'))
    LIMIT  sqlc.arg('row_cap')) capped;

-- name: CountChequesCapped :one
SELECT count(*) FROM (
    SELECT 1
    FROM   orders.cheques
    WHERE  tenant_id = sqlc.arg('tenant_id')
    AND    (sqlc.arg('state')::text = '' OR state = sqlc.arg('state'))
    AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id'))
    AND    (sqlc.narg('due_by')::date IS NULL OR cheque_date <= sqlc.narg('due_by')::date)
    AND    (sqlc.narg('dated_after')::date IS NULL OR cheque_date > sqlc.narg('dated_after')::date)
    AND    (sqlc.narg('amount_min')::bigint IS NULL OR amount_paise >= sqlc.narg('amount_min')::bigint)
    AND    (sqlc.narg('amount_max')::bigint IS NULL OR amount_paise <= sqlc.narg('amount_max')::bigint)
    AND    (sqlc.arg('bank_prefix')::text = ''
            OR (drawee_key COLLATE "C" >= sqlc.arg('bank_prefix')::text AND drawee_key COLLATE "C" < sqlc.arg('bank_prefix')::text || chr(1114111)))
    AND    (sqlc.arg('number_prefix')::text = ''
            OR (cheque_number COLLATE "C" >= sqlc.arg('number_prefix')::text AND cheque_number COLLATE "C" < sqlc.arg('number_prefix')::text || chr(1114111)))
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    LIMIT  sqlc.arg('row_cap')) capped;

-- name: CountDepositSlipsCapped :one
SELECT count(*) FROM (
    SELECT 1
    FROM   orders.deposit_slips s
    WHERE  s.tenant_id = sqlc.arg('tenant_id')
    AND    (sqlc.narg('bank_account_ids')::uuid[] IS NULL OR s.bank_account_id = ANY(sqlc.narg('bank_account_ids')::uuid[]))
    AND    (sqlc.narg('states')::text[] IS NULL OR s.state = ANY(sqlc.narg('states')::text[]))
    AND    (sqlc.narg('created_from')::timestamptz IS NULL OR s.created_at >= sqlc.narg('created_from')::timestamptz)
    AND    (sqlc.narg('created_to')::timestamptz IS NULL OR s.created_at < sqlc.narg('created_to')::timestamptz)
    AND    (sqlc.narg('number_seq')::bigint IS NULL OR s.number_seq = sqlc.narg('number_seq')::bigint)
    LIMIT  sqlc.arg('row_cap')) capped;

-- name: CountReceiptsCapped :one
SELECT count(*) FROM (
    SELECT 1
    FROM   orders.receipts
    WHERE  tenant_id = sqlc.arg('tenant_id')
    AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR status = ANY(sqlc.arg('statuses')::text[]))
    AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR method = ANY(sqlc.arg('methods')::text[]))
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR COALESCE(customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]), false))
    AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
    AND    (sqlc.narg('order_id')::uuid IS NULL OR order_id = sqlc.narg('order_id')::uuid)
    AND    (sqlc.narg('received_from')::date IS NULL OR received_on >= sqlc.narg('received_from')::date)
    AND    (sqlc.narg('received_to')::date IS NULL OR received_on <= sqlc.narg('received_to')::date)
    AND    (NOT sqlc.arg('searching')::boolean
            OR (number_key >= sqlc.arg('number_prefix')::text AND number_key < sqlc.arg('number_prefix')::text || chr(1114111))
            OR (reference <> '' AND reference_key >= sqlc.arg('reference_prefix')::text AND reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
            OR COALESCE(customer_lead_id = ANY(sqlc.arg('search_lead_ids')::uuid[]), false))
    LIMIT  sqlc.arg('row_cap')) capped;
