-- Orders module — the receivables list and the due-date / reminder writers (backlog
-- receivables, migration 20261130040001). Reads the projection only; the status (not due,
-- due soon, due today, overdue) and the ageing bucket are derived in Go from due_on, so the
-- statement filters on a due-date RANGE the handler computed on the company's business day.

-- name: ListReceivablesPage :many
-- Open receivables (outstanding > 0), oldest due date first. Keyset on (due_on, invoice_id)
-- through idx_orders_receivables_tenant_open_due. The lead scope is bound as a uuid array
-- (restrict_leads false = the whole company).
SELECT invoice_id, order_id, customer_lead_id, invoice_number, issued_at, due_on,
       billed_paise, received_paise, credited_paise, written_off_paise, charges_paise, outstanding_paise, in_cheques_paise,
       last_reminded_at
FROM   orders.receivables
WHERE  tenant_id         = sqlc.arg('tenant_id')
AND    outstanding_paise >= 1
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('due_from')::date IS NULL OR due_on >= sqlc.narg('due_from')::date)
AND    (sqlc.narg('due_to')::date   IS NULL OR due_on <= sqlc.narg('due_to')::date)
AND    (NOT sqlc.arg('has_cursor')::boolean
        OR (due_on, invoice_id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid))
ORDER  BY due_on, invoice_id
LIMIT  sqlc.arg('row_limit');

-- name: ListReceivablesPageUnfiltered :many
-- The receivables list as it opens (the whole company, no filter): ListReceivablesPage without its
-- catch-all filters. Under a generic plan those arms collapse the page's estimate to one row, and
-- reading and sorting the company's open receivables then prices under the ordered walk of
-- idx_orders_receivables_tenant_open_due; this one walks it under either plan (EXPLAIN-gated).
SELECT invoice_id, order_id, customer_lead_id, invoice_number, issued_at, due_on,
       billed_paise, received_paise, credited_paise, written_off_paise, charges_paise, outstanding_paise, in_cheques_paise,
       last_reminded_at
FROM   orders.receivables
WHERE  tenant_id         = sqlc.arg('tenant_id')
AND    outstanding_paise >= 1
AND    (NOT sqlc.arg('has_cursor')::boolean
        OR (due_on, invoice_id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid))
ORDER  BY due_on, invoice_id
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
-- The one cross-tenant read of the scan job (platform scope): the companies that have something owed.
SELECT DISTINCT tenant_id
FROM   orders.receivables
WHERE  outstanding_paise >= 1;

-- name: ListReceivablesToAlert :many
-- Open receivables due on or before the bound (due soon, due today, overdue), oldest due date first,
-- keyset on (due_on, invoice_id) through idx_orders_receivables_tenant_open_due. in_cheques_paise comes
-- back so the job skips an invoice that cheques in hand or at the bank already cover (it is not a WHERE
-- term: a column-to-column filter would turn the index walk into a sort).
SELECT invoice_id, order_id, customer_lead_id, invoice_number, due_on, outstanding_paise, in_cheques_paise, alert_tier, alert_on
FROM   orders.receivables
WHERE  tenant_id         = sqlc.arg('tenant_id')
AND    outstanding_paise >= 1
AND    due_on            <= sqlc.arg('due_to')::date
AND    (NOT sqlc.arg('has_cursor')::boolean
        OR (due_on, invoice_id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid))
ORDER  BY due_on, invoice_id
LIMIT  sqlc.arg('row_limit');

-- name: StampReceivableAlert :execrows
-- Records the tier the scan alerted for and the business day, in the transaction that wrote the event.
UPDATE orders.receivables
SET    alert_tier = sqlc.arg('alert_tier'), alert_on = sqlc.arg('alert_on')::date
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    invoice_id = sqlc.arg('invoice_id');
