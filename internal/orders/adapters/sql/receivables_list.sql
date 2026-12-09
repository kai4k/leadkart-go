-- Orders module — the receivables list and the due-date / reminder writers (backlog
-- receivables, migration 20261130040001). Reads the projection only; the status (not due,
-- due soon, due today, overdue) and the ageing bucket are derived in Go from due_on, so the
-- statement filters on a due-date RANGE the handler computed on the company's business day.

-- name: ListReceivablesPage :many
-- Open receivables (outstanding > 0), invoices and opening receivables alike (migration 20261210040001),
-- oldest due date first. A credit (outstanding < 0) is never listed or aged; it covers its customer's open
-- opening receivables oldest first, read-side (preflight m16, orders.opening_credit_applied): a row's
-- outstanding_paise is what is left after that cover (credit_applied_paise), and a row the cover clears is
-- not listed. Only opening rows call the function (one customer's rows each). Keyset on (due_on, document_id)
-- through idx_orders_receivables_tenant_open_due; the first page binds the low sentinel (-infinity, the
-- nil uuid), so the keyset is always a row comparison the walk starts from. The lead scope is bound as a
-- uuid array (restrict_leads false = the whole company). The filters are catch-all arms, so the reader
-- plans it custom (pg.Transactor.JoinTxPgxTenantCustomPlans; EXPLAIN-gated per filter shape).
SELECT r.document_kind, r.document_id, r.invoice_id, r.order_id, r.opening_receivable_id, r.customer_lead_id, r.invoice_number,
       r.issued_at, r.due_on, r.billed_paise, r.received_paise, r.credited_paise, r.written_off_paise, r.charges_paise,
       (r.outstanding_paise - c.applied)::bigint AS outstanding_paise, c.applied AS credit_applied_paise, r.in_cheques_paise,
       r.last_reminded_at
FROM   orders.receivables r
CROSS  JOIN LATERAL (
         SELECT (CASE WHEN r.document_kind = 'opening'
                      THEN orders.opening_credit_applied(r.tenant_id, r.customer_lead_id, r.due_on, r.document_id, r.outstanding_paise)
                      ELSE 0 END)::bigint AS applied) c
WHERE  r.tenant_id         = sqlc.arg('tenant_id')
AND    r.outstanding_paise >= 1
AND    CASE WHEN r.document_kind = 'opening' THEN r.outstanding_paise - c.applied >= 1 ELSE true END
AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('due_from')::date IS NULL OR r.due_on >= sqlc.narg('due_from')::date)
AND    (sqlc.narg('due_to')::date   IS NULL OR r.due_on <= sqlc.narg('due_to')::date)
AND    (r.due_on, r.document_id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid)
ORDER  BY r.due_on, r.document_id
LIMIT  sqlc.arg('row_limit');

-- name: GetReceivable :one
SELECT invoice_id, order_id, customer_lead_id, invoice_number, issued_at, due_on,
       billed_paise, received_paise, credited_paise, written_off_paise, charges_paise, outstanding_paise, in_cheques_paise,
       last_reminded_at
FROM   orders.receivables
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    invoice_id = sqlc.arg('invoice_id');

-- name: LockReceivable :one
-- The row a due-date change reads and rewrites; FOR UPDATE so two extensions queue.
SELECT issued_at, due_on
FROM   orders.receivables
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    invoice_id = sqlc.arg('invoice_id')
FOR    UPDATE;

-- name: SetReceivableDueOn :exec
UPDATE orders.receivables
SET    due_on = sqlc.arg('due_on'), updated_at = now(), alert_tier = NULL, alert_on = NULL
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    invoice_id = sqlc.arg('invoice_id');

-- name: InsertDueDateChange :exec
INSERT INTO orders.invoice_due_date_changes (
    id, tenant_id, invoice_id, from_due_on, to_due_on, reason, created_by_membership_id, changed_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('invoice_id'), sqlc.arg('from_due_on'),
    sqlc.arg('to_due_on'), sqlc.arg('reason'), sqlc.arg('changed_by'), sqlc.arg('changed_at')
);

-- name: InsertPaymentReminder :exec
INSERT INTO orders.payment_reminder_log (
    id, tenant_id, invoice_id, channel, note, created_by_membership_id, reminded_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('invoice_id'), sqlc.arg('channel'),
    sqlc.arg('note'), sqlc.arg('reminded_by'), sqlc.arg('reminded_at')
);

-- name: TouchReceivableReminded :execrows
UPDATE orders.receivables
SET    last_reminded_at = sqlc.arg('reminded_at'), updated_at = now()
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    invoice_id = sqlc.arg('invoice_id');

-- name: ListPaymentReminders :many
SELECT id, invoice_id, channel, note, created_by_membership_id, reminded_at
FROM   orders.payment_reminder_log
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    invoice_id = sqlc.arg('invoice_id')
ORDER  BY reminded_at DESC, id DESC
LIMIT  50;

-- name: ListTenantsWithOpenReceivables :many
-- The one cross-tenant read of the scan job (platform scope): the companies that have an invoice owed.
-- An opening receivable is never alerted: an imported old bill is not a reminder the company asked for.
SELECT DISTINCT tenant_id
FROM   orders.receivables
WHERE  outstanding_paise >= 1
AND    document_kind = 'invoice';

-- name: ListReceivablesToAlert :many
-- Open receivables due on or before the bound (due soon, due today, overdue), oldest due date first,
-- keyset on (due_on, document_id) through idx_orders_receivables_tenant_open_due (an invoice's document_id
-- is its invoice_id; opening receivables are filtered out of the walk: never alerted). in_cheques_paise
-- comes back so the job skips an invoice that cheques in hand or at the bank already cover (it is not a
-- WHERE term: a column-to-column filter would turn the index walk into a sort).
SELECT document_id AS invoice_id, order_id, customer_lead_id, invoice_number, due_on, outstanding_paise, in_cheques_paise, alert_tier, alert_on
FROM   orders.receivables
WHERE  tenant_id         = sqlc.arg('tenant_id')
AND    outstanding_paise >= 1
AND    document_kind     = 'invoice'
AND    due_on            <= sqlc.arg('due_to')::date
AND    (NOT sqlc.arg('has_cursor')::boolean
        OR (due_on, document_id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid))
ORDER  BY due_on, document_id
LIMIT  sqlc.arg('row_limit');

-- name: StampReceivableAlert :execrows
-- Records the tier the scan alerted for and the business day, in the transaction that wrote the event.
UPDATE orders.receivables
SET    alert_tier = sqlc.arg('alert_tier'), alert_on = sqlc.arg('alert_on')::date
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    invoice_id = sqlc.arg('invoice_id');
