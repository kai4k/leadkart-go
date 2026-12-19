-- Orders module — the receivables list and the due-date / reminder writers (backlog
-- receivables, migration 20261130040001). Reads the projection only; the status (not due,
-- due soon, due today, overdue) and the ageing bucket are derived in Go from due_on, so the
-- statement filters on a due-date RANGE the handler computed on the company's business day.

-- name: ListReceivablesPage :many
-- Open receivables (outstanding > 0), invoices and opening receivables alike (migration 20261210040001),
-- oldest due date first. A row's outstanding_paise is the stored settlement (plan 2 Task 11): what the bill owes net
-- of the credit applied to it (applied_in_paise) and of its own credit used (applied_out_paise); a credit
-- (outstanding < 0) is never listed or aged, and covers a bill only once it is applied. Each page row answers its
-- customer's credit to apply (orders.customer_credit_to_apply_paise: receipts on account and receivables below zero,
-- each through its partial index), called on the page after the LIMIT, never on the rows the walk passes. Keyset on
-- (due_on, document_id) through idx_orders_receivables_tenant_open_due; the first page binds the low sentinel
-- (-infinity, the nil uuid), so the keyset is always a row comparison the walk starts from. The lead scope is bound as a
-- uuid array (restrict_leads false = the whole company). missing_bill_number narrows to the opening bills imported
-- without a number (?missing=bill_number, lane OA round 1): an open opening row with no number whose entry is a
-- bill (a difference has none to miss), walked in order through idx_orders_receivables_opening_no_number
-- (review N-2: the cost is the numberless openings', never the whole book's) and read by the entry's primary
-- key for the rows the walk reaches (a scalar subquery, so it stays a per-row probe and never becomes a join
-- that costs the walk its order). It is written "not a difference": the only other kind with no number, an
-- on-account receipt, is a credit and never open (outstanding >= 1), and the inequality's estimate keeps the
-- planner on the ordered walk where an equality's 0.5% default would read every numberless row and sort. The
-- filters are catch-all arms, so the reader plans it custom (pg.Transactor.JoinTxPgxTenantCustomPlans;
-- EXPLAIN-gated per filter shape, openings and credits seeded).
SELECT p.document_kind, p.document_id, p.invoice_id, p.order_id, p.opening_receivable_id, p.customer_lead_id, p.invoice_number,
       p.issued_at, p.due_on, p.billed_paise, p.received_paise, p.credited_paise, p.written_off_paise, p.charges_paise,
       p.outstanding_paise, p.applied_in_paise, p.applied_out_paise, p.in_cheques_paise, p.last_reminded_at,
       orders.customer_credit_to_apply_paise(p.tenant_id, p.customer_lead_id)::bigint AS customer_credit_to_apply_paise,
       COALESCE(orders.order_settling(p.tenant_id, p.order_id), false)::boolean AS settling
FROM   (SELECT r.tenant_id, r.document_kind, r.document_id, r.invoice_id, r.order_id, r.opening_receivable_id, r.customer_lead_id,
               r.invoice_number, r.issued_at, r.due_on, r.billed_paise, r.received_paise, r.credited_paise, r.written_off_paise,
               r.charges_paise, r.outstanding_paise, r.applied_in_paise, r.applied_out_paise, r.in_cheques_paise, r.last_reminded_at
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
        AND    (r.due_on, r.document_id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid)
        ORDER  BY r.due_on, r.document_id
        LIMIT  sqlc.arg('row_limit')) p
ORDER  BY p.due_on, p.document_id;

-- name: ListReceivablesByOutstandingDesc :many
-- ListReceivablesPage sorted by the stored outstanding, largest first, through
-- idx_orders_receivables_tenant_outstanding; the first page binds the high sentinel.
-- This and the other sort statements: readers must use the custom-plan tx (gated under Custom plans only).
SELECT p.document_kind, p.document_id, p.invoice_id, p.order_id, p.opening_receivable_id, p.customer_lead_id, p.invoice_number,
       p.issued_at, p.due_on, p.billed_paise, p.received_paise, p.credited_paise, p.written_off_paise, p.charges_paise,
       p.outstanding_paise, p.applied_in_paise, p.applied_out_paise, p.in_cheques_paise, p.last_reminded_at,
       orders.customer_credit_to_apply_paise(p.tenant_id, p.customer_lead_id)::bigint AS customer_credit_to_apply_paise,
       COALESCE(orders.order_settling(p.tenant_id, p.order_id), false)::boolean AS settling
FROM   (SELECT r.tenant_id, r.document_kind, r.document_id, r.invoice_id, r.order_id, r.opening_receivable_id, r.customer_lead_id,
               r.invoice_number, r.issued_at, r.due_on, r.billed_paise, r.received_paise, r.credited_paise, r.written_off_paise,
               r.charges_paise, r.outstanding_paise, r.applied_in_paise, r.applied_out_paise, r.in_cheques_paise, r.last_reminded_at
        FROM   orders.receivables r
        WHERE  r.tenant_id         = sqlc.arg('tenant_id')
        AND    r.outstanding_paise >= 1
        AND    r.outstanding_paise <= 9223372036854775807 -- do not remove; TestReceivableSorts_ReadTheirIndex depends on it (names the partial index of this sort)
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
        AND    (r.outstanding_paise, r.document_id) < (sqlc.arg('cursor_outstanding')::bigint, sqlc.arg('cursor_id')::uuid)
        ORDER  BY r.outstanding_paise DESC, r.document_id DESC
        LIMIT  sqlc.arg('row_limit')) p
ORDER  BY p.outstanding_paise DESC, p.document_id DESC;

-- name: ListReceivablesByOutstandingAsc :many
-- The same walk smallest first; the first page binds the low sentinel (0, the nil uuid).
SELECT p.document_kind, p.document_id, p.invoice_id, p.order_id, p.opening_receivable_id, p.customer_lead_id, p.invoice_number,
       p.issued_at, p.due_on, p.billed_paise, p.received_paise, p.credited_paise, p.written_off_paise, p.charges_paise,
       p.outstanding_paise, p.applied_in_paise, p.applied_out_paise, p.in_cheques_paise, p.last_reminded_at,
       orders.customer_credit_to_apply_paise(p.tenant_id, p.customer_lead_id)::bigint AS customer_credit_to_apply_paise,
       COALESCE(orders.order_settling(p.tenant_id, p.order_id), false)::boolean AS settling
FROM   (SELECT r.tenant_id, r.document_kind, r.document_id, r.invoice_id, r.order_id, r.opening_receivable_id, r.customer_lead_id,
               r.invoice_number, r.issued_at, r.due_on, r.billed_paise, r.received_paise, r.credited_paise, r.written_off_paise,
               r.charges_paise, r.outstanding_paise, r.applied_in_paise, r.applied_out_paise, r.in_cheques_paise, r.last_reminded_at
        FROM   orders.receivables r
        WHERE  r.tenant_id         = sqlc.arg('tenant_id')
        AND    r.outstanding_paise >= 1
        AND    r.outstanding_paise <= 9223372036854775807 -- do not remove; TestReceivableSorts_ReadTheirIndex depends on it (names the partial index of this sort)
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
        AND    (r.outstanding_paise, r.document_id) > (sqlc.arg('cursor_outstanding')::bigint, sqlc.arg('cursor_id')::uuid)
        ORDER  BY r.outstanding_paise, r.document_id
        LIMIT  sqlc.arg('row_limit')) p
ORDER  BY p.outstanding_paise, p.document_id;

-- name: ListReceivablesByIssuedDesc :many
-- ListReceivablesPage sorted by the issue instant, newest first, through idx_orders_receivables_tenant_issued.
SELECT p.document_kind, p.document_id, p.invoice_id, p.order_id, p.opening_receivable_id, p.customer_lead_id, p.invoice_number,
       p.issued_at, p.due_on, p.billed_paise, p.received_paise, p.credited_paise, p.written_off_paise, p.charges_paise,
       p.outstanding_paise, p.applied_in_paise, p.applied_out_paise, p.in_cheques_paise, p.last_reminded_at,
       orders.customer_credit_to_apply_paise(p.tenant_id, p.customer_lead_id)::bigint AS customer_credit_to_apply_paise,
       COALESCE(orders.order_settling(p.tenant_id, p.order_id), false)::boolean AS settling
FROM   (SELECT r.tenant_id, r.document_kind, r.document_id, r.invoice_id, r.order_id, r.opening_receivable_id, r.customer_lead_id,
               r.invoice_number, r.issued_at, r.due_on, r.billed_paise, r.received_paise, r.credited_paise, r.written_off_paise,
               r.charges_paise, r.outstanding_paise, r.applied_in_paise, r.applied_out_paise, r.in_cheques_paise, r.last_reminded_at
        FROM   orders.receivables r
        WHERE  r.tenant_id         = sqlc.arg('tenant_id')
        AND    r.outstanding_paise >= 1
        AND    r.outstanding_paise <= 9223372036854775807 -- do not remove; TestReceivableSorts_ReadTheirIndex depends on it (names the partial index of this sort)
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
        AND    (r.issued_at, r.document_id) < (sqlc.arg('cursor_issued_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
        ORDER  BY r.issued_at DESC, r.document_id DESC
        LIMIT  sqlc.arg('row_limit')) p
ORDER  BY p.issued_at DESC, p.document_id DESC;

-- name: GetReceivable :one
-- One invoice's receivable, with the same settlement as a list row (plan 2 Task 11 fix round): the stored outstanding,
-- the credit applied to it (applied_in_paise) and its own credit used (applied_out_paise), and its customer's credit
-- to apply (orders.customer_credit_to_apply_paise, once for the one row).
SELECT invoice_id, order_id, customer_lead_id, invoice_number, issued_at, due_on,
       billed_paise, received_paise, credited_paise, written_off_paise, charges_paise, outstanding_paise,
       applied_in_paise, applied_out_paise, in_cheques_paise, last_reminded_at,
       orders.customer_credit_to_apply_paise(tenant_id, customer_lead_id)::bigint AS customer_credit_to_apply_paise,
       COALESCE(orders.order_settling(tenant_id, order_id), false)::boolean AS settling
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
-- The one cross-tenant read of the scan job (platform scope): the companies that have something owed, an
-- invoice or an opening receivable (preflight M4: the old books' open bills are reminded of too).
SELECT DISTINCT tenant_id
FROM   orders.receivables
WHERE  outstanding_paise >= 1;

-- name: ListReceivablesToAlert :many
-- Open receivables due on or before the bound (due soon, due today, overdue), invoices and opening
-- receivables alike (preflight M4), oldest due date first, keyset on (due_on, document_id) through
-- idx_orders_receivables_tenant_open_due. outstanding_paise is the stored settlement (plan 2 Task 11): a bill the
-- customer's applied credit cleared is no longer open, so the walk never reaches it; an unapplied credit clears
-- nothing. The job skips an invoice that cheques in hand or at the bank already cover (in_cheques_paise): not a
-- WHERE term, as a column-to-column filter would turn the index walk into a sort. An opening without a number
-- carries its entry's kind (lane OA round 1: a bill imported without its number is named by its date, issued_at;
-- the difference is the opening balance), read by the entry's key for those rows only.
SELECT r.document_kind, r.document_id, r.order_id, r.customer_lead_id, r.invoice_number, r.due_on,
       r.outstanding_paise, r.in_cheques_paise, r.alert_tier, r.alert_on,
       r.issued_at,
       (CASE WHEN r.document_kind = 'opening' AND r.invoice_number = ''
             THEN COALESCE((SELECT o.kind FROM orders.opening_receivables o
                            WHERE o.id = r.opening_receivable_id AND o.tenant_id = r.tenant_id), '')
             ELSE '' END)::text AS opening_kind
FROM   orders.receivables r
WHERE  r.tenant_id         = sqlc.arg('tenant_id')
AND    r.outstanding_paise >= 1
AND    r.due_on            <= sqlc.arg('due_to')::date
AND    (NOT sqlc.arg('has_cursor')::boolean
        OR (r.due_on, r.document_id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid))
ORDER  BY r.due_on, r.document_id
LIMIT  sqlc.arg('row_limit');

-- name: StampReceivableAlert :execrows
-- Records the tier the scan alerted for and the business day, in the transaction that wrote the event:
-- the receivable by its key (an invoice's or an opening receivable's).
UPDATE orders.receivables
SET    alert_tier = sqlc.arg('alert_tier'), alert_on = sqlc.arg('alert_on')::date
WHERE  tenant_id     = sqlc.arg('tenant_id')
AND    document_kind = sqlc.arg('document_kind')
AND    document_id   = sqlc.arg('document_id');
