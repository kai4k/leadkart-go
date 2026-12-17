-- Orders module — customer receipts (migration 20261217010001; apply-credit spec 2026-12-14): money received, RCT-0001,
-- with or without bills. A receipt is customer money (M): it is inserted and changed only under its customer's money lock
-- (P), which the adapter checks before any write. Its facts are written once; only its on-account and refunded amounts,
-- its earmark and its cancellation move, under the row's FOR NO KEY UPDATE lock. Never deleted (20261217010002 takes
-- DELETE from the application role). RLS scopes every read to the company; the reads key on tenant_id too.

-- name: InsertReceipt :exec
INSERT INTO orders.receipts (
    id, tenant_id, number_seq, customer_lead_id, amount_paise, method, from_order_id, reference, received_on, notes,
    on_account_paise, refunded_paise, order_id, earmark, earmark_reason, version, created_at, created_by_membership_id, operator_person_id,
    cancelled_at, cancel_reason, cancelled_by_membership_id, cancelled_by_operator_person_id, cancel_order_request, cancel_requested_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('number_seq'), sqlc.arg('customer_lead_id'), sqlc.arg('amount_paise'),
    sqlc.arg('method'), sqlc.narg('from_order_id'), sqlc.arg('reference'), sqlc.arg('received_on'), sqlc.arg('notes'),
    sqlc.arg('on_account_paise'), sqlc.arg('refunded_paise'), sqlc.narg('order_id'), sqlc.arg('earmark'), sqlc.arg('earmark_reason'),
    sqlc.arg('version'), sqlc.arg('created_at'), sqlc.narg('created_by_membership_id'), sqlc.narg('operator_person_id'), sqlc.narg('cancelled_at'),
    sqlc.arg('cancel_reason'), sqlc.narg('cancelled_by_membership_id'), sqlc.narg('cancelled_by_operator_person_id'),
    sqlc.narg('cancel_order_request')::jsonb, sqlc.narg('cancel_requested_at')
);

-- name: GetReceipt :one
-- One receipt by its key, unlocked.
SELECT sqlc.embed(r)
FROM   orders.receipts r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.id        = sqlc.arg('id');

-- name: GetReceiptForUpdate :one
-- One receipt by its key, row-locked FOR NO KEY UPDATE (R3): a foreign key naming the receipt (an order's
-- token_receipt_id, an advance refund's receipt_id) takes KEY SHARE, which this lock never blocks. Taken under the
-- customer's money lock.
SELECT sqlc.embed(r)
FROM   orders.receipts r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.id        = sqlc.arg('id')
FOR NO KEY UPDATE;

-- name: UpdateReceipt :execrows
-- The receipt's moving parts, at the version it was read at (0 rows: another writer moved it, which the row lock and
-- the money lock rule out; the adapter answers an error).
UPDATE orders.receipts SET
    on_account_paise                = sqlc.arg('on_account_paise'),
    refunded_paise                  = sqlc.arg('refunded_paise'),
    earmark                         = sqlc.arg('earmark'),
    earmark_reason                  = sqlc.arg('earmark_reason'),
    version                         = sqlc.arg('version'),
    cancelled_at                    = sqlc.narg('cancelled_at'),
    cancel_reason                   = sqlc.arg('cancel_reason'),
    cancelled_by_membership_id      = sqlc.narg('cancelled_by_membership_id'),
    cancelled_by_operator_person_id = sqlc.narg('cancelled_by_operator_person_id'),
    token_requested_at              = sqlc.narg('token_requested_at'),
    cancel_order_request            = sqlc.narg('cancel_order_request')::jsonb,
    cancel_requested_at             = sqlc.narg('cancel_requested_at')
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
AND    version   = sqlc.arg('prior_version');

-- name: ListEarmarkedReceiptIDsByOrder :many
-- The order's receipts still earmarked (pending or held, not cancelled), through idx_orders_receipts_order_earmarked,
-- whose predicate this spells. An order keeps a handful at most; the adapter sorts them by id.
SELECT r.id
FROM   orders.receipts r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.order_id  = sqlc.arg('order_id')
AND    r.earmark IN ('pending', 'held')
AND    r.cancelled_at IS NULL;

-- name: GetHeldPaiseOfOrder :one
-- The money the order holds as its token: the amounts of its held receipts, not cancelled, read from
-- idx_orders_receipts_order_earmarked alone (it carries amount_paise and earmark).
SELECT COALESCE(SUM(r.amount_paise), 0)::bigint AS held_paise
FROM   orders.receipts r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.order_id  = sqlc.arg('order_id')
AND    r.earmark   = 'held'
AND    r.cancelled_at IS NULL;

-- name: GetReceiptsByIDs :many
-- A handful of receipts by primary key in one read (an order's earmarked receipts on the order read), in id order,
-- unlocked: one probe of the key (tenant_id, id) per asked id (`LIMIT 1`: exact, the key is unique), a distinct list. Written as `id = ANY($2)`, a generic
-- plan walked a customer index of the company with the ids as an index filter.
SELECT sqlc.embed(r)
FROM   unnest(sqlc.arg('ids')::uuid[]) AS x(id)
CROSS  JOIN LATERAL (SELECT k.id FROM orders.receipts k
                     WHERE  k.tenant_id = sqlc.arg('tenant_id') AND k.id = x.id
                     LIMIT  1) hit
JOIN   orders.receipts r ON r.tenant_id = sqlc.arg('tenant_id') AND r.id = hit.id
ORDER  BY r.id;

-- name: ListReceiptsByDateDesc :many
-- The receipts list (GET /orders/receipts) sorted by the receipt's date (ADR 0089, list sort and filter), newest first: keyset on (received_on, id) DESC,
-- the first page included (a bound above or below every row, never a NULL arm). One statement per sort and direction, each
-- served by its own index (idx_orders_receipts_tenant_date). Filters are off at their neutral value, and every arm folds
-- under a custom plan (the reader plans custom, pg.Transactor.JoinTxPgxTenantCustomPlans): a NULL customer_lead_id or
-- order_id = every one; no statuses or methods = every one; a NULL received_from or received_to = open end;
-- restrict_leads false = the whole company (else the caller's lead scope, ADR 0075); searching false = no search, else a
-- prefix range over the stored number or reference key, or one of the customers whose name matched (the caller's scope
-- already applied to them). status is the stored derived status, one of cancelled | pending | held | applied | unapplied | partly_applied. Two
-- facts of the page's rows ride along, each a probe of a primary key run only where it can matter (CASE): the order's
-- invoiced_at for a receipt held as its token (a held token waits for the invoice's money step from then), and whether a
-- cancelled receipt's order step is still on its way (its order still names it as its token and no outcome is recorded).
-- The order's number_seq rides along the same way (a probe of the order's key per page row: never one read per row from the
-- handler). EXPLAIN-gated per sort and filter shape (receipt_reads_explain_integration_test.go).
SELECT r.id, r.number_seq, r.customer_lead_id, r.amount_paise, r.on_account_paise, r.refunded_paise, r.method, r.reference,
       r.received_on, r.order_id, r.earmark, r.earmark_reason, r.created_at, r.cancelled_at,
       COALESCE(r.cancel_requested_at, r.cancelled_at, r.token_requested_at, r.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN r.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN r.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN r.cancelled_at IS NOT NULL AND r.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = r.id FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = r.tenant_id AND e.receipt_id = r.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   orders.receipts r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (sqlc.narg('order_id')::uuid IS NULL OR r.order_id = sqlc.narg('order_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
AND    (NOT sqlc.arg('searching')::boolean
        OR (r.number_key >= sqlc.arg('number_prefix')::text AND r.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
        OR (r.reference <> '' AND r.reference_key >= sqlc.arg('reference_prefix')::text AND r.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
        OR r.customer_lead_id = ANY(sqlc.arg('search_lead_ids')::uuid[]))
AND    (r.received_on, r.id) < (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
ORDER  BY r.received_on DESC, r.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListReceiptsByDateAsc :many
-- The receipts list (GET /orders/receipts) sorted by the receipt's date (ADR 0089, list sort and filter), oldest first: keyset on (received_on, id) ASC,
-- the first page included (a bound above or below every row, never a NULL arm). One statement per sort and direction, each
-- served by its own index (idx_orders_receipts_tenant_date). Filters are off at their neutral value, and every arm folds
-- under a custom plan (the reader plans custom, pg.Transactor.JoinTxPgxTenantCustomPlans): a NULL customer_lead_id or
-- order_id = every one; no statuses or methods = every one; a NULL received_from or received_to = open end;
-- restrict_leads false = the whole company (else the caller's lead scope, ADR 0075); searching false = no search, else a
-- prefix range over the stored number or reference key, or one of the customers whose name matched (the caller's scope
-- already applied to them). status is the stored derived status, one of cancelled | pending | held | applied | unapplied | partly_applied. Two
-- facts of the page's rows ride along, each a probe of a primary key run only where it can matter (CASE): the order's
-- invoiced_at for a receipt held as its token (a held token waits for the invoice's money step from then), and whether a
-- cancelled receipt's order step is still on its way (its order still names it as its token and no outcome is recorded).
-- The order's number_seq rides along the same way (a probe of the order's key per page row: never one read per row from the
-- handler). EXPLAIN-gated per sort and filter shape (receipt_reads_explain_integration_test.go).
SELECT r.id, r.number_seq, r.customer_lead_id, r.amount_paise, r.on_account_paise, r.refunded_paise, r.method, r.reference,
       r.received_on, r.order_id, r.earmark, r.earmark_reason, r.created_at, r.cancelled_at,
       COALESCE(r.cancel_requested_at, r.cancelled_at, r.token_requested_at, r.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN r.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN r.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN r.cancelled_at IS NOT NULL AND r.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = r.id FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = r.tenant_id AND e.receipt_id = r.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   orders.receipts r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (sqlc.narg('order_id')::uuid IS NULL OR r.order_id = sqlc.narg('order_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
AND    (NOT sqlc.arg('searching')::boolean
        OR (r.number_key >= sqlc.arg('number_prefix')::text AND r.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
        OR (r.reference <> '' AND r.reference_key >= sqlc.arg('reference_prefix')::text AND r.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
        OR r.customer_lead_id = ANY(sqlc.arg('search_lead_ids')::uuid[]))
AND    (r.received_on, r.id) > (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
ORDER  BY r.received_on ASC, r.id ASC
LIMIT  sqlc.arg('row_limit');

-- name: ListReceiptsByAmountDesc :many
-- The receipts list (GET /orders/receipts) sorted by the receipt's amount (ADR 0089, list sort and filter), largest first: keyset on (amount_paise, id) DESC,
-- the first page included (a bound above or below every row, never a NULL arm). One statement per sort and direction, each
-- served by its own index (idx_orders_receipts_tenant_amount). Filters are off at their neutral value, and every arm folds
-- under a custom plan (the reader plans custom, pg.Transactor.JoinTxPgxTenantCustomPlans): a NULL customer_lead_id or
-- order_id = every one; no statuses or methods = every one; a NULL received_from or received_to = open end;
-- restrict_leads false = the whole company (else the caller's lead scope, ADR 0075); searching false = no search, else a
-- prefix range over the stored number or reference key, or one of the customers whose name matched (the caller's scope
-- already applied to them). status is the stored derived status, one of cancelled | pending | held | applied | unapplied | partly_applied. Two
-- facts of the page's rows ride along, each a probe of a primary key run only where it can matter (CASE): the order's
-- invoiced_at for a receipt held as its token (a held token waits for the invoice's money step from then), and whether a
-- cancelled receipt's order step is still on its way (its order still names it as its token and no outcome is recorded).
-- The order's number_seq rides along the same way (a probe of the order's key per page row: never one read per row from the
-- handler). EXPLAIN-gated per sort and filter shape (receipt_reads_explain_integration_test.go).
SELECT r.id, r.number_seq, r.customer_lead_id, r.amount_paise, r.on_account_paise, r.refunded_paise, r.method, r.reference,
       r.received_on, r.order_id, r.earmark, r.earmark_reason, r.created_at, r.cancelled_at,
       COALESCE(r.cancel_requested_at, r.cancelled_at, r.token_requested_at, r.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN r.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN r.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN r.cancelled_at IS NOT NULL AND r.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = r.id FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = r.tenant_id AND e.receipt_id = r.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   orders.receipts r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (sqlc.narg('order_id')::uuid IS NULL OR r.order_id = sqlc.narg('order_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
AND    (NOT sqlc.arg('searching')::boolean
        OR (r.number_key >= sqlc.arg('number_prefix')::text AND r.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
        OR (r.reference <> '' AND r.reference_key >= sqlc.arg('reference_prefix')::text AND r.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
        OR r.customer_lead_id = ANY(sqlc.arg('search_lead_ids')::uuid[]))
AND    (r.amount_paise, r.id) < (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
ORDER  BY r.amount_paise DESC, r.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListReceiptsByAmountAsc :many
-- The receipts list (GET /orders/receipts) sorted by the receipt's amount (ADR 0089, list sort and filter), smallest first: keyset on (amount_paise, id) ASC,
-- the first page included (a bound above or below every row, never a NULL arm). One statement per sort and direction, each
-- served by its own index (idx_orders_receipts_tenant_amount). Filters are off at their neutral value, and every arm folds
-- under a custom plan (the reader plans custom, pg.Transactor.JoinTxPgxTenantCustomPlans): a NULL customer_lead_id or
-- order_id = every one; no statuses or methods = every one; a NULL received_from or received_to = open end;
-- restrict_leads false = the whole company (else the caller's lead scope, ADR 0075); searching false = no search, else a
-- prefix range over the stored number or reference key, or one of the customers whose name matched (the caller's scope
-- already applied to them). status is the stored derived status, one of cancelled | pending | held | applied | unapplied | partly_applied. Two
-- facts of the page's rows ride along, each a probe of a primary key run only where it can matter (CASE): the order's
-- invoiced_at for a receipt held as its token (a held token waits for the invoice's money step from then), and whether a
-- cancelled receipt's order step is still on its way (its order still names it as its token and no outcome is recorded).
-- The order's number_seq rides along the same way (a probe of the order's key per page row: never one read per row from the
-- handler). EXPLAIN-gated per sort and filter shape (receipt_reads_explain_integration_test.go).
SELECT r.id, r.number_seq, r.customer_lead_id, r.amount_paise, r.on_account_paise, r.refunded_paise, r.method, r.reference,
       r.received_on, r.order_id, r.earmark, r.earmark_reason, r.created_at, r.cancelled_at,
       COALESCE(r.cancel_requested_at, r.cancelled_at, r.token_requested_at, r.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN r.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN r.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN r.cancelled_at IS NOT NULL AND r.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = r.id FROM orders.orders o WHERE o.tenant_id = r.tenant_id AND o.id = r.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = r.tenant_id AND e.receipt_id = r.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   orders.receipts r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id'))
AND    (sqlc.narg('order_id')::uuid IS NULL OR r.order_id = sqlc.narg('order_id'))
AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
AND    (NOT sqlc.arg('searching')::boolean
        OR (r.number_key >= sqlc.arg('number_prefix')::text AND r.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
        OR (r.reference <> '' AND r.reference_key >= sqlc.arg('reference_prefix')::text AND r.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
        OR r.customer_lead_id = ANY(sqlc.arg('search_lead_ids')::uuid[]))
AND    (r.amount_paise, r.id) > (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
ORDER  BY r.amount_paise ASC, r.id ASC
LIMIT  sqlc.arg('row_limit');
