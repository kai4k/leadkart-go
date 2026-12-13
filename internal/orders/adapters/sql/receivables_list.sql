-- Orders module — the receivables list and the due-date / reminder writers (backlog
-- receivables, migration 20261130040001). Reads the projection only; the status (not due,
-- due soon, due today, overdue) and the ageing bucket are derived in Go from due_on, so the
-- statement filters on a due-date RANGE the handler computed on the company's business day.

-- name: ListReceivablesPage :many
-- Open receivables (outstanding > 0), invoices and opening receivables alike (migration 20261210040001),
-- oldest due date first. A credit (outstanding < 0) is never listed or aged; it covers its customer's open
-- opening receivables oldest first, read-side (preflight m16, orders.opening_cover): a row's
-- outstanding_paise is what is left after that cover (credit_applied_paise), and a row the cover clears is
-- not listed. The cover is read for the opening rows the walk reaches, each through its customer's
-- openings (idx_orders_receivables_openings); OFFSET 0 keeps the lateral subquery whole, so its
-- document_kind test gates it (an invoice row reads nothing) instead of filtering the joined rows. Keyset on (due_on, document_id) through
-- idx_orders_receivables_tenant_open_due; the first page binds the low sentinel (-infinity, the nil uuid),
-- so the keyset is always a row comparison the walk starts from. The lead scope is bound as a uuid array
-- (restrict_leads false = the whole company). missing_bill_number narrows to the opening bills imported
-- without a number (?missing=bill_number, lane OA round 1): an open opening row with no number whose entry is a
-- bill (a difference has none to miss), walked in order through idx_orders_receivables_opening_no_number
-- (review N-2: the cost is the numberless openings', never the whole book's) and read by the entry's primary
-- key for the rows the walk reaches (a scalar subquery, so it stays a per-row probe and never becomes a join
-- that costs the walk its order). It is written "not a difference": the only other kind with no number, an
-- on-account receipt, is a credit and never open (outstanding >= 1), and the inequality's estimate keeps the
-- planner on the ordered walk where an equality's 0.5% default would read every numberless row and sort. The
-- filters are catch-all arms, so the reader plans it custom (pg.Transactor.JoinTxPgxTenantCustomPlans;
-- EXPLAIN-gated per filter shape, openings and credits seeded).
SELECT r.document_kind, r.document_id, r.invoice_id, r.order_id, r.opening_receivable_id, r.customer_lead_id, r.invoice_number,
       r.issued_at, r.due_on, r.billed_paise, r.received_paise, r.credited_paise, r.written_off_paise, r.charges_paise,
       (r.outstanding_paise - COALESCE(c.applied_paise, 0))::bigint AS outstanding_paise,
       COALESCE(c.applied_paise, 0)::bigint AS credit_applied_paise, r.in_cheques_paise, r.last_reminded_at
FROM   orders.receivables r
LEFT   JOIN LATERAL (
         SELECT oc.applied_paise FROM orders.opening_cover(r.tenant_id, r.customer_lead_id) AS oc(document_id, applied_paise)
         WHERE  r.document_kind = 'opening' AND oc.document_id = r.document_id
         OFFSET 0) c ON true
WHERE  r.tenant_id         = sqlc.arg('tenant_id')
AND    r.outstanding_paise >= 1
AND    r.outstanding_paise - COALESCE(c.applied_paise, 0) >= 1
AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id')::uuid)
AND    (sqlc.narg('due_from')::date IS NULL OR r.due_on >= sqlc.narg('due_from')::date)
AND    (sqlc.narg('due_to')::date   IS NULL OR r.due_on <= sqlc.narg('due_to')::date)
AND    (NOT sqlc.arg('missing_bill_number')::boolean
        OR (r.document_kind = 'opening' AND r.invoice_number = ''
            AND (SELECT o.kind FROM orders.opening_receivables o
                 WHERE o.id = r.opening_receivable_id AND o.tenant_id = r.tenant_id) <> 'difference'))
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
-- The one cross-tenant read of the scan job (platform scope): the companies that have something owed, an
-- invoice or an opening receivable (preflight M4: the old books' open bills are reminded of too).
SELECT DISTINCT tenant_id
FROM   orders.receivables
WHERE  outstanding_paise >= 1;

-- name: ListReceivablesToAlert :many
-- Open receivables due on or before the bound (due soon, due today, overdue), invoices and opening
-- receivables alike (preflight M4), oldest due date first, keyset on (due_on, document_id) through
-- idx_orders_receivables_tenant_open_due. An opening's outstanding_paise is what its customer's opening
-- credits leave (preflight m16, orders.opening_cover, read for the opening rows the walk reaches, gated
-- as in ListReceivablesPage); one they
-- clear comes back at 0 and the job skips it, as it skips an invoice that cheques in hand or at the bank
-- already cover (in_cheques_paise). Neither is a WHERE term: a column-to-column filter would turn the
-- index walk into a sort. An opening without a number carries its entry's kind (lane OA round 1: a bill
-- imported without its number is named by its date, issued_at; the difference is the opening balance),
-- read by the entry's key for those rows only.
SELECT r.document_kind, r.document_id, r.order_id, r.customer_lead_id, r.invoice_number, r.due_on,
       (r.outstanding_paise - COALESCE(c.applied_paise, 0))::bigint AS outstanding_paise, r.in_cheques_paise, r.alert_tier, r.alert_on,
       r.issued_at,
       (CASE WHEN r.document_kind = 'opening' AND r.invoice_number = ''
             THEN COALESCE((SELECT o.kind FROM orders.opening_receivables o
                            WHERE o.id = r.opening_receivable_id AND o.tenant_id = r.tenant_id), '')
             ELSE '' END)::text AS opening_kind
FROM   orders.receivables r
LEFT   JOIN LATERAL (
         SELECT oc.applied_paise FROM orders.opening_cover(r.tenant_id, r.customer_lead_id) AS oc(document_id, applied_paise)
         WHERE  r.document_kind = 'opening' AND oc.document_id = r.document_id
         OFFSET 0) c ON true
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
