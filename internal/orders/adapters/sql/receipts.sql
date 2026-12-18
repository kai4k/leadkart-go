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
-- The receipts list (GET /orders/receipts) sorted by the receipt's date (ADR 0089, list sort and filter), newest first: keyset on (received_on, id) DESC, the first
-- page included (a bound above or below every row, never a NULL arm). The company's whole list: one walk of the sort's own index
-- (idx_orders_receipts_tenant_date), the keyset in its Index Cond, no Sort; the status, method and date filters are residual of that walk, except where every
-- status asked is a rare one (cancelled, pending, held), which reads idx_orders_receipts_rare_date, the company's rare receipts alone, in the same order.
-- The reader plans custom (pg.Transactor.JoinTxPgxTenantCustomPlans), so the neutral arms fold: no statuses or methods = every one; a NULL
-- received_from or received_to = open end. A customer's, a rep's or a team's scope's (its customers that have receipts, walked per customer ScopeWalkMaxCustomers at a time and merged), an order's and a typed text's reads are the statements
-- beside this one. status is the stored derived status, one of cancelled | pending | held | applied | unapplied | partly_applied.
-- Three facts of the page's rows ride along, each a probe of a primary key run only where it can matter (CASE) after the page is cut:
-- the order's number_seq, the order's invoiced_at for a receipt held as its token (a held token waits for the invoice's money step
-- from then), and whether a cancelled receipt's order step is still on its way (its order still names it as its token and no
-- outcome is recorded). EXPLAIN-gated per sort and filter shape (receipt_reads_explain_integration_test.go).
SELECT x.id, x.number_seq, x.customer_lead_id, x.amount_paise, x.on_account_paise, x.refunded_paise, x.method, x.reference,
       x.received_on, x.order_id, x.earmark, x.earmark_reason, x.created_at, x.cancelled_at, x.pending_since,
       COALESCE(CASE WHEN x.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN x.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN x.cancelled_at IS NOT NULL AND x.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = x.id FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = x.tenant_id AND e.receipt_id = x.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM (
    SELECT r.id, r.tenant_id, r.number_seq, r.customer_lead_id, r.amount_paise, r.on_account_paise, r.refunded_paise, r.method, r.reference, r.received_on, r.order_id, r.earmark, r.earmark_reason, r.created_at, r.cancelled_at,
           COALESCE(r.cancel_requested_at, r.cancelled_at, r.token_requested_at, r.created_at)::timestamptz AS pending_since
    FROM   orders.receipts r
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
    AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
    AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
    AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
    AND    (r.received_on, r.id) < (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
    ORDER  BY r.received_on DESC, r.id DESC
    LIMIT  sqlc.arg('row_limit')) x
ORDER  BY x.received_on DESC, x.id DESC;

-- name: ListReceiptsOfCustomersByDateDesc :many
-- The receipts list sorted by the receipt's date, newest first, of the customers named (lead_ids: one customer's, or a rep's scope):
-- for each customer its receipts walked in the sort's order, one seek at a time (the first after the cursor, then each after the
-- previous: a LIMIT 1 read of idx_orders_receipts_customer_date (tenant, customer, received_on, id), the keyset in its Index Cond), at most row_limit steps a customer;
-- the page is the first row_limit of the walked keys (one sort of at most customers x row_limit keys), then read by its keys. Why
-- this shape: the planner prices one customer's rows at the table's average, a handful, and for a page of them reads them all with a
-- bitmap and sorts them; a LIMIT 1 seek is an index walk at any estimate, so a customer's history is never read past its page (ADR 0089
-- sections 6 and 7; ListDebitNotesPageOfSuppliers is the canon). The status, method and date filters are residual of each seek.
-- The facts of the page's rows are probes after the cut, as in ListReceiptsByDateDesc. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_date')::date AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = f.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) < (c.v, c.id)
             ORDER  BY y.received_on DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.received_on, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = w.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) < (w.received_on, w.id)
             ORDER  BY y.received_on DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT w.id, w.received_on FROM walk w ORDER BY w.received_on DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.received_on DESC, p.id DESC;

-- name: ListReceiptsOfOrderByDateDesc :many
-- The receipts list sorted by the receipt's date, newest first, of one order's receipts: the same walk as ListReceiptsOfCustomersByDateDesc
-- over idx_orders_receipts_order_date (tenant, order, received_on, id), the one order the party. The customer filter and the caller's scope are residual of each seek
-- (an order's receipts are a handful), as are the status, method and date filters. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(ARRAY[sqlc.arg('order_id')::uuid]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_date')::date AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.order_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.order_id = f.party
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR y.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR y.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) < (c.v, c.id)
             ORDER  BY y.received_on DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.received_on, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.order_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.order_id = w.party
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR y.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR y.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) < (w.received_on, w.id)
             ORDER  BY y.received_on DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT w.id, w.received_on FROM walk w ORDER BY w.received_on DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.received_on DESC, p.id DESC;

-- name: ListReceiptsMatchingByDateDesc :many
-- The receipts list sorted by the receipt's date, newest first, of the receipts a typed text matches: the receipts whose number or
-- reference starts with it (read through their key indexes, at most key_limit of each: the handler counts them first and refuses a
-- text that matches more, search_too_broad, so this read never sees a truncated set; each key is probed back by the receipts' key),
-- and the receipts of the customers whose name starts with it (search_lead_ids, the walk of ListReceiptsOfCustomersByDateDesc, the
-- receipts already read by key left out). The first row_limit of those, in one sort of what the LIMITs bounded (at most 2 x key_limit
-- keys, and customers x row_limit), then read by key. The caller's scope, an order or customer filter and the status, method and date
-- filters apply inside the key reads, before their LIMIT (what key_limit and the count bound is what the caller may see), and are residual of the walks. The facts of the page's rows are probes after the cut. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('search_lead_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_date')::date AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = f.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR y.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) < (c.v, c.id)
             ORDER  BY y.received_on DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.received_on, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = w.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR y.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) < (w.received_on, w.id)
             ORDER  BY y.received_on DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
) ,
keyed AS (
    SELECT h.id, h.received_on
    FROM   (
             (SELECT n.id FROM (SELECT i.id, i.customer_lead_id, i.order_id, i.method, i.status, i.received_on FROM orders.receipts i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.number_key >= sqlc.arg('number_prefix')::text AND i.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.number_key = sqlc.arg('number_prefix')::text)
              ORDER  BY i.number_key
              LIMIT  sqlc.arg('scan_cap')) n
              WHERE  TRUE
              AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR n.customer_lead_id = sqlc.narg('customer_lead_id'))
              AND    (NOT sqlc.arg('restrict_leads')::boolean OR n.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
              AND    (sqlc.narg('order_id')::uuid IS NULL OR n.order_id = sqlc.narg('order_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR n.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR n.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('received_from')::date IS NULL OR n.received_on >= sqlc.narg('received_from')::date)
              AND    (sqlc.narg('received_to')::date IS NULL OR n.received_on <= sqlc.narg('received_to')::date)
              LIMIT  sqlc.arg('key_limit'))
             UNION ALL
             (SELECT f.id FROM (SELECT i.id, i.number_key, i.customer_lead_id, i.order_id, i.method, i.status, i.received_on FROM orders.receipts i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.reference <> '' AND i.reference_key >= sqlc.arg('reference_prefix')::text AND i.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.reference_key = sqlc.arg('reference_prefix')::text)
              ORDER  BY i.reference_key
              LIMIT  sqlc.arg('scan_cap')) f
              WHERE  NOT (f.number_key >= sqlc.arg('number_prefix')::text AND f.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
              AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR f.customer_lead_id = sqlc.narg('customer_lead_id'))
              AND    (NOT sqlc.arg('restrict_leads')::boolean OR f.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
              AND    (sqlc.narg('order_id')::uuid IS NULL OR f.order_id = sqlc.narg('order_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR f.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR f.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('received_from')::date IS NULL OR f.received_on >= sqlc.narg('received_from')::date)
              AND    (sqlc.narg('received_to')::date IS NULL OR f.received_on <= sqlc.narg('received_to')::date)
              LIMIT  sqlc.arg('key_limit'))) k
    CROSS  JOIN LATERAL (
             SELECT r.id, r.received_on
             FROM   orders.receipts r
             WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = k.id
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR r.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
             AND    (r.received_on, r.id) < (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
             LIMIT  1) h
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT m.id, m.received_on FROM (SELECT w.id, w.received_on FROM walk w UNION ALL SELECT kd.id, kd.received_on FROM keyed kd) m ORDER BY m.received_on DESC, m.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.received_on DESC, p.id DESC;

-- name: ListReceiptsByDateAsc :many
-- The receipts list (GET /orders/receipts) sorted by the receipt's date (ADR 0089, list sort and filter), oldest first: keyset on (received_on, id) ASC, the first
-- page included (a bound above or below every row, never a NULL arm). The company's whole list: one walk of the sort's own index
-- (idx_orders_receipts_tenant_date), the keyset in its Index Cond, no Sort; the status, method and date filters are residual of that walk, except where every
-- status asked is a rare one (cancelled, pending, held), which reads idx_orders_receipts_rare_date, the company's rare receipts alone, in the same order.
-- The reader plans custom (pg.Transactor.JoinTxPgxTenantCustomPlans), so the neutral arms fold: no statuses or methods = every one; a NULL
-- received_from or received_to = open end. A customer's, a rep's or a team's scope's (its customers that have receipts, walked per customer ScopeWalkMaxCustomers at a time and merged), an order's and a typed text's reads are the statements
-- beside this one. status is the stored derived status, one of cancelled | pending | held | applied | unapplied | partly_applied.
-- Three facts of the page's rows ride along, each a probe of a primary key run only where it can matter (CASE) after the page is cut:
-- the order's number_seq, the order's invoiced_at for a receipt held as its token (a held token waits for the invoice's money step
-- from then), and whether a cancelled receipt's order step is still on its way (its order still names it as its token and no
-- outcome is recorded). EXPLAIN-gated per sort and filter shape (receipt_reads_explain_integration_test.go).
SELECT x.id, x.number_seq, x.customer_lead_id, x.amount_paise, x.on_account_paise, x.refunded_paise, x.method, x.reference,
       x.received_on, x.order_id, x.earmark, x.earmark_reason, x.created_at, x.cancelled_at, x.pending_since,
       COALESCE(CASE WHEN x.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN x.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN x.cancelled_at IS NOT NULL AND x.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = x.id FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = x.tenant_id AND e.receipt_id = x.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM (
    SELECT r.id, r.tenant_id, r.number_seq, r.customer_lead_id, r.amount_paise, r.on_account_paise, r.refunded_paise, r.method, r.reference, r.received_on, r.order_id, r.earmark, r.earmark_reason, r.created_at, r.cancelled_at,
           COALESCE(r.cancel_requested_at, r.cancelled_at, r.token_requested_at, r.created_at)::timestamptz AS pending_since
    FROM   orders.receipts r
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
    AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
    AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
    AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
    AND    (r.received_on, r.id) > (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
    ORDER  BY r.received_on ASC, r.id ASC
    LIMIT  sqlc.arg('row_limit')) x
ORDER  BY x.received_on ASC, x.id ASC;

-- name: ListReceiptsOfCustomersByDateAsc :many
-- The receipts list sorted by the receipt's date, oldest first, of the customers named (lead_ids: one customer's, or a rep's scope):
-- for each customer its receipts walked in the sort's order, one seek at a time (the first after the cursor, then each after the
-- previous: a LIMIT 1 read of idx_orders_receipts_customer_date (tenant, customer, received_on, id), the keyset in its Index Cond), at most row_limit steps a customer;
-- the page is the first row_limit of the walked keys (one sort of at most customers x row_limit keys), then read by its keys. Why
-- this shape: the planner prices one customer's rows at the table's average, a handful, and for a page of them reads them all with a
-- bitmap and sorts them; a LIMIT 1 seek is an index walk at any estimate, so a customer's history is never read past its page (ADR 0089
-- sections 6 and 7; ListDebitNotesPageOfSuppliers is the canon). The status, method and date filters are residual of each seek.
-- The facts of the page's rows are probes after the cut, as in ListReceiptsByDateAsc. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_date')::date AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = f.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) > (c.v, c.id)
             ORDER  BY y.received_on ASC, y.id ASC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.received_on, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = w.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) > (w.received_on, w.id)
             ORDER  BY y.received_on ASC, y.id ASC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT w.id, w.received_on FROM walk w ORDER BY w.received_on ASC, w.id ASC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.received_on ASC, p.id ASC;

-- name: ListReceiptsOfOrderByDateAsc :many
-- The receipts list sorted by the receipt's date, oldest first, of one order's receipts: the same walk as ListReceiptsOfCustomersByDateAsc
-- over idx_orders_receipts_order_date (tenant, order, received_on, id), the one order the party. The customer filter and the caller's scope are residual of each seek
-- (an order's receipts are a handful), as are the status, method and date filters. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(ARRAY[sqlc.arg('order_id')::uuid]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_date')::date AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.order_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.order_id = f.party
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR y.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR y.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) > (c.v, c.id)
             ORDER  BY y.received_on ASC, y.id ASC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.received_on, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.order_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.order_id = w.party
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR y.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR y.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) > (w.received_on, w.id)
             ORDER  BY y.received_on ASC, y.id ASC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT w.id, w.received_on FROM walk w ORDER BY w.received_on ASC, w.id ASC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.received_on ASC, p.id ASC;

-- name: ListReceiptsMatchingByDateAsc :many
-- The receipts list sorted by the receipt's date, oldest first, of the receipts a typed text matches: the receipts whose number or
-- reference starts with it (read through their key indexes, at most key_limit of each: the handler counts them first and refuses a
-- text that matches more, search_too_broad, so this read never sees a truncated set; each key is probed back by the receipts' key),
-- and the receipts of the customers whose name starts with it (search_lead_ids, the walk of ListReceiptsOfCustomersByDateAsc, the
-- receipts already read by key left out). The first row_limit of those, in one sort of what the LIMITs bounded (at most 2 x key_limit
-- keys, and customers x row_limit), then read by key. The caller's scope, an order or customer filter and the status, method and date
-- filters apply inside the key reads, before their LIMIT (what key_limit and the count bound is what the caller may see), and are residual of the walks. The facts of the page's rows are probes after the cut. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('search_lead_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_date')::date AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = f.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR y.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) > (c.v, c.id)
             ORDER  BY y.received_on ASC, y.id ASC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.received_on, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.received_on, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = w.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR y.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.received_on, y.id) > (w.received_on, w.id)
             ORDER  BY y.received_on ASC, y.id ASC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
) ,
keyed AS (
    SELECT h.id, h.received_on
    FROM   (
             (SELECT n.id FROM (SELECT i.id, i.customer_lead_id, i.order_id, i.method, i.status, i.received_on FROM orders.receipts i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.number_key >= sqlc.arg('number_prefix')::text AND i.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.number_key = sqlc.arg('number_prefix')::text)
              ORDER  BY i.number_key
              LIMIT  sqlc.arg('scan_cap')) n
              WHERE  TRUE
              AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR n.customer_lead_id = sqlc.narg('customer_lead_id'))
              AND    (NOT sqlc.arg('restrict_leads')::boolean OR n.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
              AND    (sqlc.narg('order_id')::uuid IS NULL OR n.order_id = sqlc.narg('order_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR n.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR n.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('received_from')::date IS NULL OR n.received_on >= sqlc.narg('received_from')::date)
              AND    (sqlc.narg('received_to')::date IS NULL OR n.received_on <= sqlc.narg('received_to')::date)
              LIMIT  sqlc.arg('key_limit'))
             UNION ALL
             (SELECT f.id FROM (SELECT i.id, i.number_key, i.customer_lead_id, i.order_id, i.method, i.status, i.received_on FROM orders.receipts i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.reference <> '' AND i.reference_key >= sqlc.arg('reference_prefix')::text AND i.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.reference_key = sqlc.arg('reference_prefix')::text)
              ORDER  BY i.reference_key
              LIMIT  sqlc.arg('scan_cap')) f
              WHERE  NOT (f.number_key >= sqlc.arg('number_prefix')::text AND f.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
              AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR f.customer_lead_id = sqlc.narg('customer_lead_id'))
              AND    (NOT sqlc.arg('restrict_leads')::boolean OR f.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
              AND    (sqlc.narg('order_id')::uuid IS NULL OR f.order_id = sqlc.narg('order_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR f.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR f.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('received_from')::date IS NULL OR f.received_on >= sqlc.narg('received_from')::date)
              AND    (sqlc.narg('received_to')::date IS NULL OR f.received_on <= sqlc.narg('received_to')::date)
              LIMIT  sqlc.arg('key_limit'))) k
    CROSS  JOIN LATERAL (
             SELECT r.id, r.received_on
             FROM   orders.receipts r
             WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = k.id
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR r.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
             AND    (r.received_on, r.id) > (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
             LIMIT  1) h
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT m.id, m.received_on FROM (SELECT w.id, w.received_on FROM walk w UNION ALL SELECT kd.id, kd.received_on FROM keyed kd) m ORDER BY m.received_on ASC, m.id ASC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.received_on ASC, p.id ASC;

-- name: ListReceiptsByAmountDesc :many
-- The receipts list (GET /orders/receipts) sorted by the receipt's amount (ADR 0089, list sort and filter), largest first: keyset on (amount_paise, id) DESC, the first
-- page included (a bound above or below every row, never a NULL arm). The company's whole list: one walk of the sort's own index
-- (idx_orders_receipts_tenant_amount), the keyset in its Index Cond, no Sort; the status, method and date filters are residual of that walk, except where every
-- status asked is a rare one (cancelled, pending, held), which reads idx_orders_receipts_rare_amount, the company's rare receipts alone, in the same order.
-- The reader plans custom (pg.Transactor.JoinTxPgxTenantCustomPlans), so the neutral arms fold: no statuses or methods = every one; a NULL
-- received_from or received_to = open end. A customer's, a rep's or a team's scope's (its customers that have receipts, walked per customer ScopeWalkMaxCustomers at a time and merged), an order's and a typed text's reads are the statements
-- beside this one. status is the stored derived status, one of cancelled | pending | held | applied | unapplied | partly_applied.
-- Three facts of the page's rows ride along, each a probe of a primary key run only where it can matter (CASE) after the page is cut:
-- the order's number_seq, the order's invoiced_at for a receipt held as its token (a held token waits for the invoice's money step
-- from then), and whether a cancelled receipt's order step is still on its way (its order still names it as its token and no
-- outcome is recorded). EXPLAIN-gated per sort and filter shape (receipt_reads_explain_integration_test.go).
SELECT x.id, x.number_seq, x.customer_lead_id, x.amount_paise, x.on_account_paise, x.refunded_paise, x.method, x.reference,
       x.received_on, x.order_id, x.earmark, x.earmark_reason, x.created_at, x.cancelled_at, x.pending_since,
       COALESCE(CASE WHEN x.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN x.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN x.cancelled_at IS NOT NULL AND x.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = x.id FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = x.tenant_id AND e.receipt_id = x.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM (
    SELECT r.id, r.tenant_id, r.number_seq, r.customer_lead_id, r.amount_paise, r.on_account_paise, r.refunded_paise, r.method, r.reference, r.received_on, r.order_id, r.earmark, r.earmark_reason, r.created_at, r.cancelled_at,
           COALESCE(r.cancel_requested_at, r.cancelled_at, r.token_requested_at, r.created_at)::timestamptz AS pending_since
    FROM   orders.receipts r
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
    AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
    AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
    AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
    AND    (r.amount_paise, r.id) < (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
    ORDER  BY r.amount_paise DESC, r.id DESC
    LIMIT  sqlc.arg('row_limit')) x
ORDER  BY x.amount_paise DESC, x.id DESC;

-- name: ListReceiptsOfCustomersByAmountDesc :many
-- The receipts list sorted by the receipt's amount, largest first, of the customers named (lead_ids: one customer's, or a rep's scope):
-- for each customer its receipts walked in the sort's order, one seek at a time (the first after the cursor, then each after the
-- previous: a LIMIT 1 read of idx_orders_receipts_customer_amount (tenant, customer, amount_paise, id), the keyset in its Index Cond), at most row_limit steps a customer;
-- the page is the first row_limit of the walked keys (one sort of at most customers x row_limit keys), then read by its keys. Why
-- this shape: the planner prices one customer's rows at the table's average, a handful, and for a page of them reads them all with a
-- bitmap and sorts them; a LIMIT 1 seek is an index walk at any estimate, so a customer's history is never read past its page (ADR 0089
-- sections 6 and 7; ListDebitNotesPageOfSuppliers is the canon). The status, method and date filters are residual of each seek.
-- The facts of the page's rows are probes after the cut, as in ListReceiptsByAmountDesc. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.amount_paise, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_num')::bigint AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = f.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) < (c.v, c.id)
             ORDER  BY y.amount_paise DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.amount_paise, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = w.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) < (w.amount_paise, w.id)
             ORDER  BY y.amount_paise DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT w.id, w.amount_paise FROM walk w ORDER BY w.amount_paise DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.amount_paise DESC, p.id DESC;

-- name: ListReceiptsOfOrderByAmountDesc :many
-- The receipts list sorted by the receipt's amount, largest first, of one order's receipts: the same walk as ListReceiptsOfCustomersByAmountDesc
-- over idx_orders_receipts_order_amount (tenant, order, amount_paise, id), the one order the party. The customer filter and the caller's scope are residual of each seek
-- (an order's receipts are a handful), as are the status, method and date filters. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.amount_paise, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(ARRAY[sqlc.arg('order_id')::uuid]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_num')::bigint AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.order_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.order_id = f.party
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR y.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR y.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) < (c.v, c.id)
             ORDER  BY y.amount_paise DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.amount_paise, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.order_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.order_id = w.party
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR y.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR y.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) < (w.amount_paise, w.id)
             ORDER  BY y.amount_paise DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT w.id, w.amount_paise FROM walk w ORDER BY w.amount_paise DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.amount_paise DESC, p.id DESC;

-- name: ListReceiptsMatchingByAmountDesc :many
-- The receipts list sorted by the receipt's amount, largest first, of the receipts a typed text matches: the receipts whose number or
-- reference starts with it (read through their key indexes, at most key_limit of each: the handler counts them first and refuses a
-- text that matches more, search_too_broad, so this read never sees a truncated set; each key is probed back by the receipts' key),
-- and the receipts of the customers whose name starts with it (search_lead_ids, the walk of ListReceiptsOfCustomersByAmountDesc, the
-- receipts already read by key left out). The first row_limit of those, in one sort of what the LIMITs bounded (at most 2 x key_limit
-- keys, and customers x row_limit), then read by key. The caller's scope, an order or customer filter and the status, method and date
-- filters apply inside the key reads, before their LIMIT (what key_limit and the count bound is what the caller may see), and are residual of the walks. The facts of the page's rows are probes after the cut. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.amount_paise, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('search_lead_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_num')::bigint AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = f.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR y.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) < (c.v, c.id)
             ORDER  BY y.amount_paise DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.amount_paise, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = w.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR y.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) < (w.amount_paise, w.id)
             ORDER  BY y.amount_paise DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
) ,
keyed AS (
    SELECT h.id, h.amount_paise
    FROM   (
             (SELECT n.id FROM (SELECT i.id, i.customer_lead_id, i.order_id, i.method, i.status, i.received_on FROM orders.receipts i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.number_key >= sqlc.arg('number_prefix')::text AND i.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.number_key = sqlc.arg('number_prefix')::text)
              ORDER  BY i.number_key
              LIMIT  sqlc.arg('scan_cap')) n
              WHERE  TRUE
              AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR n.customer_lead_id = sqlc.narg('customer_lead_id'))
              AND    (NOT sqlc.arg('restrict_leads')::boolean OR n.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
              AND    (sqlc.narg('order_id')::uuid IS NULL OR n.order_id = sqlc.narg('order_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR n.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR n.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('received_from')::date IS NULL OR n.received_on >= sqlc.narg('received_from')::date)
              AND    (sqlc.narg('received_to')::date IS NULL OR n.received_on <= sqlc.narg('received_to')::date)
              LIMIT  sqlc.arg('key_limit'))
             UNION ALL
             (SELECT f.id FROM (SELECT i.id, i.number_key, i.customer_lead_id, i.order_id, i.method, i.status, i.received_on FROM orders.receipts i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.reference <> '' AND i.reference_key >= sqlc.arg('reference_prefix')::text AND i.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.reference_key = sqlc.arg('reference_prefix')::text)
              ORDER  BY i.reference_key
              LIMIT  sqlc.arg('scan_cap')) f
              WHERE  NOT (f.number_key >= sqlc.arg('number_prefix')::text AND f.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
              AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR f.customer_lead_id = sqlc.narg('customer_lead_id'))
              AND    (NOT sqlc.arg('restrict_leads')::boolean OR f.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
              AND    (sqlc.narg('order_id')::uuid IS NULL OR f.order_id = sqlc.narg('order_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR f.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR f.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('received_from')::date IS NULL OR f.received_on >= sqlc.narg('received_from')::date)
              AND    (sqlc.narg('received_to')::date IS NULL OR f.received_on <= sqlc.narg('received_to')::date)
              LIMIT  sqlc.arg('key_limit'))) k
    CROSS  JOIN LATERAL (
             SELECT r.id, r.amount_paise
             FROM   orders.receipts r
             WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = k.id
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR r.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
             AND    (r.amount_paise, r.id) < (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
             LIMIT  1) h
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT m.id, m.amount_paise FROM (SELECT w.id, w.amount_paise FROM walk w UNION ALL SELECT kd.id, kd.amount_paise FROM keyed kd) m ORDER BY m.amount_paise DESC, m.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.amount_paise DESC, p.id DESC;

-- name: ListReceiptsByAmountAsc :many
-- The receipts list (GET /orders/receipts) sorted by the receipt's amount (ADR 0089, list sort and filter), smallest first: keyset on (amount_paise, id) ASC, the first
-- page included (a bound above or below every row, never a NULL arm). The company's whole list: one walk of the sort's own index
-- (idx_orders_receipts_tenant_amount), the keyset in its Index Cond, no Sort; the status, method and date filters are residual of that walk, except where every
-- status asked is a rare one (cancelled, pending, held), which reads idx_orders_receipts_rare_amount, the company's rare receipts alone, in the same order.
-- The reader plans custom (pg.Transactor.JoinTxPgxTenantCustomPlans), so the neutral arms fold: no statuses or methods = every one; a NULL
-- received_from or received_to = open end. A customer's, a rep's or a team's scope's (its customers that have receipts, walked per customer ScopeWalkMaxCustomers at a time and merged), an order's and a typed text's reads are the statements
-- beside this one. status is the stored derived status, one of cancelled | pending | held | applied | unapplied | partly_applied.
-- Three facts of the page's rows ride along, each a probe of a primary key run only where it can matter (CASE) after the page is cut:
-- the order's number_seq, the order's invoiced_at for a receipt held as its token (a held token waits for the invoice's money step
-- from then), and whether a cancelled receipt's order step is still on its way (its order still names it as its token and no
-- outcome is recorded). EXPLAIN-gated per sort and filter shape (receipt_reads_explain_integration_test.go).
SELECT x.id, x.number_seq, x.customer_lead_id, x.amount_paise, x.on_account_paise, x.refunded_paise, x.method, x.reference,
       x.received_on, x.order_id, x.earmark, x.earmark_reason, x.created_at, x.cancelled_at, x.pending_since,
       COALESCE(CASE WHEN x.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN x.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN x.cancelled_at IS NOT NULL AND x.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = x.id FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = x.tenant_id AND e.receipt_id = x.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM (
    SELECT r.id, r.tenant_id, r.number_seq, r.customer_lead_id, r.amount_paise, r.on_account_paise, r.refunded_paise, r.method, r.reference, r.received_on, r.order_id, r.earmark, r.earmark_reason, r.created_at, r.cancelled_at,
           COALESCE(r.cancel_requested_at, r.cancelled_at, r.token_requested_at, r.created_at)::timestamptz AS pending_since
    FROM   orders.receipts r
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
    AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
    AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
    AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
    AND    (r.amount_paise, r.id) > (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
    ORDER  BY r.amount_paise ASC, r.id ASC
    LIMIT  sqlc.arg('row_limit')) x
ORDER  BY x.amount_paise ASC, x.id ASC;

-- name: ListReceiptsOfCustomersByAmountAsc :many
-- The receipts list sorted by the receipt's amount, smallest first, of the customers named (lead_ids: one customer's, or a rep's scope):
-- for each customer its receipts walked in the sort's order, one seek at a time (the first after the cursor, then each after the
-- previous: a LIMIT 1 read of idx_orders_receipts_customer_amount (tenant, customer, amount_paise, id), the keyset in its Index Cond), at most row_limit steps a customer;
-- the page is the first row_limit of the walked keys (one sort of at most customers x row_limit keys), then read by its keys. Why
-- this shape: the planner prices one customer's rows at the table's average, a handful, and for a page of them reads them all with a
-- bitmap and sorts them; a LIMIT 1 seek is an index walk at any estimate, so a customer's history is never read past its page (ADR 0089
-- sections 6 and 7; ListDebitNotesPageOfSuppliers is the canon). The status, method and date filters are residual of each seek.
-- The facts of the page's rows are probes after the cut, as in ListReceiptsByAmountAsc. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.amount_paise, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_num')::bigint AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = f.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) > (c.v, c.id)
             ORDER  BY y.amount_paise ASC, y.id ASC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.amount_paise, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = w.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) > (w.amount_paise, w.id)
             ORDER  BY y.amount_paise ASC, y.id ASC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT w.id, w.amount_paise FROM walk w ORDER BY w.amount_paise ASC, w.id ASC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.amount_paise ASC, p.id ASC;

-- name: ListReceiptsOfOrderByAmountAsc :many
-- The receipts list sorted by the receipt's amount, smallest first, of one order's receipts: the same walk as ListReceiptsOfCustomersByAmountAsc
-- over idx_orders_receipts_order_amount (tenant, order, amount_paise, id), the one order the party. The customer filter and the caller's scope are residual of each seek
-- (an order's receipts are a handful), as are the status, method and date filters. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.amount_paise, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(ARRAY[sqlc.arg('order_id')::uuid]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_num')::bigint AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.order_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.order_id = f.party
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR y.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR y.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) > (c.v, c.id)
             ORDER  BY y.amount_paise ASC, y.id ASC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.amount_paise, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.order_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.order_id = w.party
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR y.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR y.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) > (w.amount_paise, w.id)
             ORDER  BY y.amount_paise ASC, y.id ASC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT w.id, w.amount_paise FROM walk w ORDER BY w.amount_paise ASC, w.id ASC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.amount_paise ASC, p.id ASC;

-- name: ListReceiptsMatchingByAmountAsc :many
-- The receipts list sorted by the receipt's amount, smallest first, of the receipts a typed text matches: the receipts whose number or
-- reference starts with it (read through their key indexes, at most key_limit of each: the handler counts them first and refuses a
-- text that matches more, search_too_broad, so this read never sees a truncated set; each key is probed back by the receipts' key),
-- and the receipts of the customers whose name starts with it (search_lead_ids, the walk of ListReceiptsOfCustomersByAmountAsc, the
-- receipts already read by key left out). The first row_limit of those, in one sort of what the LIMITs bounded (at most 2 x key_limit
-- keys, and customers x row_limit), then read by key. The caller's scope, an order or customer filter and the status, method and date
-- filters apply inside the key reads, before their LIMIT (what key_limit and the count bound is what the caller may see), and are residual of the walks. The facts of the page's rows are probes after the cut. EXPLAIN-gated (receipt_reads_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.amount_paise, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('search_lead_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_num')::bigint AS v, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = f.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR y.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) > (c.v, c.id)
             ORDER  BY y.amount_paise ASC, y.id ASC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.amount_paise, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.customer_lead_id AS party
             FROM   orders.receipts y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.customer_lead_id = w.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR y.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR y.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR y.received_on <= sqlc.narg('received_to')::date)
             AND    (y.amount_paise, y.id) > (w.amount_paise, w.id)
             ORDER  BY y.amount_paise ASC, y.id ASC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
) ,
keyed AS (
    SELECT h.id, h.amount_paise
    FROM   (
             (SELECT n.id FROM (SELECT i.id, i.customer_lead_id, i.order_id, i.method, i.status, i.received_on FROM orders.receipts i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.number_key >= sqlc.arg('number_prefix')::text AND i.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.number_key = sqlc.arg('number_prefix')::text)
              ORDER  BY i.number_key
              LIMIT  sqlc.arg('scan_cap')) n
              WHERE  TRUE
              AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR n.customer_lead_id = sqlc.narg('customer_lead_id'))
              AND    (NOT sqlc.arg('restrict_leads')::boolean OR n.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
              AND    (sqlc.narg('order_id')::uuid IS NULL OR n.order_id = sqlc.narg('order_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR n.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR n.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('received_from')::date IS NULL OR n.received_on >= sqlc.narg('received_from')::date)
              AND    (sqlc.narg('received_to')::date IS NULL OR n.received_on <= sqlc.narg('received_to')::date)
              LIMIT  sqlc.arg('key_limit'))
             UNION ALL
             (SELECT f.id FROM (SELECT i.id, i.number_key, i.customer_lead_id, i.order_id, i.method, i.status, i.received_on FROM orders.receipts i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.reference <> '' AND i.reference_key >= sqlc.arg('reference_prefix')::text AND i.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.reference_key = sqlc.arg('reference_prefix')::text)
              ORDER  BY i.reference_key
              LIMIT  sqlc.arg('scan_cap')) f
              WHERE  NOT (f.number_key >= sqlc.arg('number_prefix')::text AND f.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
              AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR f.customer_lead_id = sqlc.narg('customer_lead_id'))
              AND    (NOT sqlc.arg('restrict_leads')::boolean OR f.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
              AND    (sqlc.narg('order_id')::uuid IS NULL OR f.order_id = sqlc.narg('order_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR f.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR f.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('received_from')::date IS NULL OR f.received_on >= sqlc.narg('received_from')::date)
              AND    (sqlc.narg('received_to')::date IS NULL OR f.received_on <= sqlc.narg('received_to')::date)
              LIMIT  sqlc.arg('key_limit'))) k
    CROSS  JOIN LATERAL (
             SELECT r.id, r.amount_paise
             FROM   orders.receipts r
             WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = k.id
             AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR r.customer_lead_id = sqlc.narg('customer_lead_id'))
             AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
             AND    (sqlc.narg('order_id')::uuid IS NULL OR r.order_id = sqlc.narg('order_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('received_from')::date IS NULL OR r.received_on >= sqlc.narg('received_from')::date)
             AND    (sqlc.narg('received_to')::date IS NULL OR r.received_on <= sqlc.narg('received_to')::date)
             AND    (r.amount_paise, r.id) > (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
             LIMIT  1) h
)
SELECT t.id, t.number_seq, t.customer_lead_id, t.amount_paise, t.on_account_paise, t.refunded_paise, t.method, t.reference,
       t.received_on, t.order_id, t.earmark, t.earmark_reason, t.created_at, t.cancelled_at,
       COALESCE(t.cancel_requested_at, t.cancelled_at, t.token_requested_at, t.created_at)::timestamptz AS pending_since,
       COALESCE(CASE WHEN t.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN t.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id)
        END)::timestamptz AS order_invoiced_at,
       -- scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the
       -- whole table once per page
       (CASE WHEN t.cancelled_at IS NOT NULL AND t.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = t.id FROM orders.orders o WHERE o.tenant_id = t.tenant_id AND o.id = t.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = t.tenant_id AND e.receipt_id = t.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM   (SELECT m.id, m.amount_paise FROM (SELECT w.id, w.amount_paise FROM walk w UNION ALL SELECT kd.id, kd.amount_paise FROM keyed kd) m ORDER BY m.amount_paise ASC, m.id ASC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   orders.receipts t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.amount_paise ASC, p.id ASC;

-- name: CountReceiptSearchKeys :one
-- How many receipts a typed text matches by their number or their reference, among the ones the caller may see and asked for (the scope, customer, order, status, method and date filters of the read), counting at most probe_limit of each (the handler
-- asks for one more than the most a search may read, key_limit): the receipts list refuses a text that matches more
-- (search_too_broad), so ListReceiptsMatching never reads a truncated set. Each side is a range of its key index under its LIMIT; the reference side leaves
-- out what the number side counted.
SELECT count(*)::int AS matches,
       -- the key ranges are read only up to scan_cap rows (residuals apply outside): a range that fills it may hold more matches than were read,
       -- so the count is not complete and the search is too broad whatever it kept
       ((SELECT count(*) FROM (SELECT 1 FROM orders.receipts c WHERE c.tenant_id = sqlc.arg('tenant_id')
                               AND c.number_key >= sqlc.arg('number_prefix')::text AND c.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
                               AND    (NOT sqlc.arg('exact_only')::boolean OR c.number_key = sqlc.arg('number_prefix')::text)
                               ORDER BY c.number_key LIMIT sqlc.arg('scan_cap')) c1) >= sqlc.arg('scan_cap')
        OR (SELECT count(*) FROM (SELECT 1 FROM orders.receipts c WHERE c.tenant_id = sqlc.arg('tenant_id')
                                  AND c.reference <> '' AND c.reference_key >= sqlc.arg('reference_prefix')::text AND c.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
                                  AND    (NOT sqlc.arg('exact_only')::boolean OR c.reference_key = sqlc.arg('reference_prefix')::text)
                                  ORDER BY c.reference_key LIMIT sqlc.arg('scan_cap')) c2) >= sqlc.arg('scan_cap'))::boolean AS capped
FROM (
    (SELECT n.id FROM (SELECT i.id, i.customer_lead_id, i.order_id, i.method, i.status, i.received_on FROM orders.receipts i
     WHERE  i.tenant_id = sqlc.arg('tenant_id')
     AND    i.number_key >= sqlc.arg('number_prefix')::text AND i.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
     AND    (NOT sqlc.arg('exact_only')::boolean OR i.number_key = sqlc.arg('number_prefix')::text)
     ORDER  BY i.number_key
     LIMIT  sqlc.arg('scan_cap')) n
     WHERE  TRUE
     AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR n.customer_lead_id = sqlc.narg('customer_lead_id'))
     AND    (NOT sqlc.arg('restrict_leads')::boolean OR n.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
     AND    (sqlc.narg('order_id')::uuid IS NULL OR n.order_id = sqlc.narg('order_id'))
     AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR n.method = ANY(sqlc.arg('methods')::text[]))
     AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR n.status = ANY(sqlc.arg('statuses')::text[]))
     AND    (sqlc.narg('received_from')::date IS NULL OR n.received_on >= sqlc.narg('received_from')::date)
     AND    (sqlc.narg('received_to')::date IS NULL OR n.received_on <= sqlc.narg('received_to')::date)
     LIMIT  sqlc.arg('probe_limit'))
    UNION ALL
    (SELECT f.id FROM (SELECT i.id, i.number_key, i.customer_lead_id, i.order_id, i.method, i.status, i.received_on FROM orders.receipts i
     WHERE  i.tenant_id = sqlc.arg('tenant_id')
     AND    i.reference <> '' AND i.reference_key >= sqlc.arg('reference_prefix')::text AND i.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
     AND    (NOT sqlc.arg('exact_only')::boolean OR i.reference_key = sqlc.arg('reference_prefix')::text)
     ORDER  BY i.reference_key
     LIMIT  sqlc.arg('scan_cap')) f
     WHERE  NOT (f.number_key >= sqlc.arg('number_prefix')::text AND f.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
     AND    (sqlc.narg('customer_lead_id')::uuid IS NULL OR f.customer_lead_id = sqlc.narg('customer_lead_id'))
     AND    (NOT sqlc.arg('restrict_leads')::boolean OR f.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
     AND    (sqlc.narg('order_id')::uuid IS NULL OR f.order_id = sqlc.narg('order_id'))
     AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR f.method = ANY(sqlc.arg('methods')::text[]))
     AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR f.status = ANY(sqlc.arg('statuses')::text[]))
     AND    (sqlc.narg('received_from')::date IS NULL OR f.received_on >= sqlc.narg('received_from')::date)
     AND    (sqlc.narg('received_to')::date IS NULL OR f.received_on <= sqlc.narg('received_to')::date)
     LIMIT  sqlc.arg('probe_limit'))) k;

-- name: ListReceiptCustomersOfScope :many
-- The customers of a rep's scope that have a receipt: the scope is every lead assigned to the rep, most of them prospects who never paid,
-- and the list reads only those, customer by customer. One
-- indexed probe of the receipts' customer index (idx_orders_receipts_customer_amount) per lead of the scope, in the receipts' own schema.
SELECT s.id::uuid AS customer_lead_id
FROM   unnest(sqlc.arg('lead_ids')::uuid[]) AS s(id)
WHERE  EXISTS (SELECT 1 FROM orders.receipts r WHERE r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = s.id);
