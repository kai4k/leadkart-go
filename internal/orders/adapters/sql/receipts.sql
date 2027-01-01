-- Orders module — customer receipts (migration 20261217010001; apply-credit spec 2026-12-14): money received, RCT-0001,
-- with or without bills. A receipt is customer money (M): it is inserted and changed only under its customer's money lock
-- (P), which the adapter checks before any write. Its facts are written once; only its on-account and refunded amounts,
-- its earmark and its cancellation move, under the row's FOR NO KEY UPDATE lock. Never deleted (20261217010002 takes
-- DELETE from the application role). RLS scopes every read to the company; the reads key on tenant_id too.

-- name: InsertReceipt :exec
INSERT INTO orders.receipts (
    id, tenant_id, number_seq, customer_lead_id, amount_paise, method, from_order_id, reference, received_on, notes,
    on_account_paise, refunded_paise, order_id, earmark, earmark_reason, version, created_at, created_by_membership_id, operator_person_id,
    cancelled_at, cancel_reason, cancelled_by_membership_id, cancelled_by_operator_person_id, cancel_order_request, cancel_requested_at,
    seller, buyer
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('number_seq'), sqlc.arg('customer_lead_id'), sqlc.arg('amount_paise'),
    sqlc.arg('method'), sqlc.narg('from_order_id'), sqlc.arg('reference'), sqlc.arg('received_on'), sqlc.arg('notes'),
    sqlc.arg('on_account_paise'), sqlc.arg('refunded_paise'), sqlc.narg('order_id'), sqlc.arg('earmark'), sqlc.arg('earmark_reason'),
    sqlc.arg('version'), sqlc.arg('created_at'), sqlc.narg('created_by_membership_id'), sqlc.narg('operator_person_id'), sqlc.narg('cancelled_at'),
    sqlc.arg('cancel_reason'), sqlc.narg('cancelled_by_membership_id'), sqlc.narg('cancelled_by_operator_person_id'),
    sqlc.narg('cancel_order_request')::jsonb, sqlc.narg('cancel_requested_at'),
    sqlc.arg('seller')::jsonb, sqlc.arg('buyer')::jsonb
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

-- name: ListReceiptsByIDs :many
-- The rows of the page a walk of the receipts list answered (WalkReceipts*): read by id, the caller keeps the walk's order. Three facts of the page's rows
-- ride along, each a probe of a primary key run only where it can matter (CASE): the order's number_seq, the order's invoiced_at for a receipt held as its
-- token (a held token waits for the invoice's money step from then), and whether a cancelled receipt's order step is still on its way (its order still names it
-- as its token and no outcome is recorded). Scalar subqueries, not EXISTS: an EXISTS in the select list may be planned as a hashed subplan, a scan of the whole table once per page.
SELECT x.id, x.number_seq, x.customer_lead_id, x.amount_paise, x.on_account_paise, x.refunded_paise, x.method, x.reference,
       x.received_on, x.order_id, x.earmark, x.earmark_reason, x.created_at, x.cancelled_at, x.pending_since, x.version,
       COALESCE(CASE WHEN x.order_id IS NOT NULL
             THEN (SELECT o.number_seq FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id)
        END, 0)::bigint AS order_number_seq,
       (CASE WHEN x.earmark = 'held'
             THEN (SELECT o.invoiced_at FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id)
        END)::timestamptz AS order_invoiced_at,
       (CASE WHEN x.cancelled_at IS NOT NULL AND x.order_id IS NOT NULL
             THEN COALESCE((SELECT o.token_receipt_id = x.id FROM orders.orders o WHERE o.tenant_id = x.tenant_id AND o.id = x.order_id), false)
                  AND (SELECT e.receipt_id FROM orders.receipt_order_effects e WHERE e.tenant_id = x.tenant_id AND e.receipt_id = x.id) IS NULL
             ELSE false
        END)::boolean AS order_effect_pending
FROM (
    SELECT r.id, r.tenant_id, r.number_seq, r.customer_lead_id, r.amount_paise, r.on_account_paise, r.refunded_paise, r.method, r.reference, r.received_on, r.order_id, r.earmark, r.earmark_reason, r.created_at, r.cancelled_at, r.version,
           COALESCE(r.cancel_requested_at, r.cancelled_at, r.token_requested_at, r.created_at)::timestamptz AS pending_since
    FROM   orders.receipts r
    WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = ANY(sqlc.arg('ids')::uuid[])) x;

-- name: ListReceiptCustomersOfScope :many
-- The customers of a rep's scope that have a receipt, at most max_customers of them (the caller asks for one more than it will read per customer, and a
-- scope with more is the company's walk): the scope is every lead assigned to the rep, most of them prospects who never paid. One probe of the receipts'
-- customer index (idx_orders_receipts_customer_amount) per lead examined, the first scan_budget leads of the scope at most (a scope with more is the
-- company's walk, decided before this runs), stopped by the LIMIT once enough have paid; EXPLAIN-gated (ReadsUnder).
-- A LATERAL probe with its own LIMIT 1, not an EXISTS: a semi join may be planned (generically) as a merge join that reads the customer index from its first
-- customer to its last.
SELECT s.id::uuid AS customer_lead_id
FROM   unnest(sqlc.arg('lead_ids')::uuid[]) WITH ORDINALITY AS s(id, ord)
CROSS  JOIN LATERAL (SELECT 1 FROM orders.receipts r WHERE r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = s.id LIMIT 1) p
WHERE  s.ord <= sqlc.arg('scan_budget')::integer
LIMIT  sqlc.arg('max_customers')::integer;

-- name: ListReceiptKeysOfScopeByDateDesc :many
-- A rep's scope with no filter, read as one statement: for each of its paying customers (lead_ids, at most as many as the caller allows) the first
-- row_limit receipts after the keyset in the sort's order (a LIMIT of the customer's own index idx_orders_receipts_customer_date, the keyset in its Index
-- Cond), the first row_limit of all of them. At most customers x row_limit index entries, in one round trip. EXPLAIN-gated (MergedWalks).
SELECT k.id, k.received_on, k.amount_paise
FROM   unnest(sqlc.arg('lead_ids')::uuid[]) AS f(party)
CROSS  JOIN LATERAL (
         SELECT y.id, y.received_on, y.amount_paise
         FROM   orders.receipts y
         WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.customer_lead_id = f.party
         AND    (y.received_on, y.id) < (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
         ORDER  BY y.received_on DESC, y.id DESC
         LIMIT  sqlc.arg('row_limit')::integer) k
ORDER  BY k.received_on DESC, k.id DESC
LIMIT  sqlc.arg('row_limit')::integer;

-- name: ListReceiptKeysOfScopeByDateAsc :many
-- The scope's receipts by the receipt's date, oldest first (see ListReceiptKeysOfScopeByDateDesc).
SELECT k.id, k.received_on, k.amount_paise
FROM   unnest(sqlc.arg('lead_ids')::uuid[]) AS f(party)
CROSS  JOIN LATERAL (
         SELECT y.id, y.received_on, y.amount_paise
         FROM   orders.receipts y
         WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.customer_lead_id = f.party
         AND    (y.received_on, y.id) > (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
         ORDER  BY y.received_on ASC, y.id ASC
         LIMIT  sqlc.arg('row_limit')::integer) k
ORDER  BY k.received_on ASC, k.id ASC
LIMIT  sqlc.arg('row_limit')::integer;

-- name: ListReceiptKeysOfScopeByAmountDesc :many
-- The scope's receipts by the amount, largest first (see ListReceiptKeysOfScopeByDateDesc), over idx_orders_receipts_customer_amount.
SELECT k.id, k.received_on, k.amount_paise
FROM   unnest(sqlc.arg('lead_ids')::uuid[]) AS f(party)
CROSS  JOIN LATERAL (
         SELECT y.id, y.received_on, y.amount_paise
         FROM   orders.receipts y
         WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.customer_lead_id = f.party
         AND    (y.amount_paise, y.id) < (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
         ORDER  BY y.amount_paise DESC, y.id DESC
         LIMIT  sqlc.arg('row_limit')::integer) k
ORDER  BY k.amount_paise DESC, k.id DESC
LIMIT  sqlc.arg('row_limit')::integer;

-- name: ListReceiptKeysOfScopeByAmountAsc :many
-- The scope's receipts by the amount, smallest first (see ListReceiptKeysOfScopeByAmountDesc).
SELECT k.id, k.received_on, k.amount_paise
FROM   unnest(sqlc.arg('lead_ids')::uuid[]) AS f(party)
CROSS  JOIN LATERAL (
         SELECT y.id, y.received_on, y.amount_paise
         FROM   orders.receipts y
         WHERE  y.tenant_id = sqlc.arg('tenant_id') AND y.customer_lead_id = f.party
         AND    (y.amount_paise, y.id) > (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
         ORDER  BY y.amount_paise ASC, y.id ASC
         LIMIT  sqlc.arg('row_limit')::integer) k
ORDER  BY k.amount_paise ASC, k.id ASC
LIMIT  sqlc.arg('row_limit')::integer;

-- BEGIN generated by internal/orders/adapters/receiptsqlgen (go generate ./internal/orders/adapters, then go tool sqlc generate)
-- name: WalkReceiptsByDateDesc :many
-- The receipts list (GET /orders/receipts) by the receipt's date, newest first: a walk of idx_orders_receipts_tenant_date (a customer's idx_orders_receipts_customer_date, an order's idx_orders_receipts_order_date, the rare statuses' idx_orders_receipts_rare_date), the date range in the seek, the status, method, scope and typed text residual.
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_date)::date AS received_on, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
             AND    (sqlc.narg(received_from)::date IS NULL OR received_on >= sqlc.narg(received_from)::date)
             AND    (sqlc.narg(received_to)::date IS NULL OR received_on <= sqlc.narg(received_to)::date)
                 AND    (received_on, id) < (c.received_on, c.id)
                 ORDER  BY received_on DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
             AND    (sqlc.narg(received_from)::date IS NULL OR received_on >= sqlc.narg(received_from)::date)
             AND    (sqlc.narg(received_to)::date IS NULL OR received_on <= sqlc.narg(received_to)::date)
                 AND    (received_on, id) < (w.received_on, w.id)
                 ORDER  BY received_on DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.received_on, t.amount_paise, t.customer_lead_id, t.order_id, t.method, t.status, t.number_key, t.reference, t.reference_key,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkReceiptsByDateAsc :many
-- The receipts list by the receipt's date, oldest first (see WalkReceiptsByDateDesc).
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_date)::date AS received_on, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
             AND    (sqlc.narg(received_from)::date IS NULL OR received_on >= sqlc.narg(received_from)::date)
             AND    (sqlc.narg(received_to)::date IS NULL OR received_on <= sqlc.narg(received_to)::date)
                 AND    (received_on, id) > (c.received_on, c.id)
                 ORDER  BY received_on ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
             AND    (sqlc.narg(received_from)::date IS NULL OR received_on >= sqlc.narg(received_from)::date)
             AND    (sqlc.narg(received_to)::date IS NULL OR received_on <= sqlc.narg(received_to)::date)
                 AND    (received_on, id) > (w.received_on, w.id)
                 ORDER  BY received_on ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.received_on, t.amount_paise, t.customer_lead_id, t.order_id, t.method, t.status, t.number_key, t.reference, t.reference_key,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkReceiptsByAmountDesc :many
-- The receipts list by the amount, largest first: a walk of idx_orders_receipts_tenant_amount (a customer's idx_orders_receipts_customer_amount, an order's idx_orders_receipts_order_amount, the rare statuses' idx_orders_receipts_rare_amount); the date range is residual here.
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_num)::bigint AS amount_paise, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (sqlc.narg(received_from)::date IS NULL OR s.received_on >= sqlc.narg(received_from)::date)
            AND (sqlc.narg(received_to)::date IS NULL OR s.received_on <= sqlc.narg(received_to)::date)
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
                 AND    (amount_paise, id) < (c.amount_paise, c.id)
                 ORDER  BY amount_paise DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (sqlc.narg(received_from)::date IS NULL OR s.received_on >= sqlc.narg(received_from)::date)
            AND (sqlc.narg(received_to)::date IS NULL OR s.received_on <= sqlc.narg(received_to)::date)
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
                 AND    (amount_paise, id) < (w.amount_paise, w.id)
                 ORDER  BY amount_paise DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.received_on, t.amount_paise, t.customer_lead_id, t.order_id, t.method, t.status, t.number_key, t.reference, t.reference_key,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkReceiptsByAmountAsc :many
-- The receipts list by the amount, smallest first (see WalkReceiptsByAmountDesc).
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_num)::bigint AS amount_paise, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (sqlc.narg(received_from)::date IS NULL OR s.received_on >= sqlc.narg(received_from)::date)
            AND (sqlc.narg(received_to)::date IS NULL OR s.received_on <= sqlc.narg(received_to)::date)
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
                 AND    (amount_paise, id) > (c.amount_paise, c.id)
                 ORDER  BY amount_paise ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (sqlc.narg(received_from)::date IS NULL OR s.received_on >= sqlc.narg(received_from)::date)
            AND (sqlc.narg(received_to)::date IS NULL OR s.received_on <= sqlc.narg(received_to)::date)
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
                 AND    (amount_paise, id) > (w.amount_paise, w.id)
                 ORDER  BY amount_paise ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.received_on, t.amount_paise, t.customer_lead_id, t.order_id, t.method, t.status, t.number_key, t.reference, t.reference_key,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkReceiptsByDateDescBatch :batchmany
-- The receipts list (GET /orders/receipts) by the receipt's date, newest first: a walk of idx_orders_receipts_tenant_date (a customer's idx_orders_receipts_customer_date, an order's idx_orders_receipts_order_date, the rare statuses' idx_orders_receipts_rare_date), the date range in the seek, the status, method, scope and typed text residual.
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_date)::date AS received_on, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
             AND    (sqlc.narg(received_from)::date IS NULL OR received_on >= sqlc.narg(received_from)::date)
             AND    (sqlc.narg(received_to)::date IS NULL OR received_on <= sqlc.narg(received_to)::date)
                 AND    (received_on, id) < (c.received_on, c.id)
                 ORDER  BY received_on DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
             AND    (sqlc.narg(received_from)::date IS NULL OR received_on >= sqlc.narg(received_from)::date)
             AND    (sqlc.narg(received_to)::date IS NULL OR received_on <= sqlc.narg(received_to)::date)
                 AND    (received_on, id) < (w.received_on, w.id)
                 ORDER  BY received_on DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.received_on, t.amount_paise, t.customer_lead_id, t.order_id, t.method, t.status, t.number_key, t.reference, t.reference_key,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkReceiptsByDateAscBatch :batchmany
-- The receipts list by the receipt's date, oldest first (see WalkReceiptsByDateDesc).
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_date)::date AS received_on, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
             AND    (sqlc.narg(received_from)::date IS NULL OR received_on >= sqlc.narg(received_from)::date)
             AND    (sqlc.narg(received_to)::date IS NULL OR received_on <= sqlc.narg(received_to)::date)
                 AND    (received_on, id) > (c.received_on, c.id)
                 ORDER  BY received_on ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
             AND    (sqlc.narg(received_from)::date IS NULL OR received_on >= sqlc.narg(received_from)::date)
             AND    (sqlc.narg(received_to)::date IS NULL OR received_on <= sqlc.narg(received_to)::date)
                 AND    (received_on, id) > (w.received_on, w.id)
                 ORDER  BY received_on ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.received_on, t.amount_paise, t.customer_lead_id, t.order_id, t.method, t.status, t.number_key, t.reference, t.reference_key,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkReceiptsByAmountDescBatch :batchmany
-- The receipts list by the amount, largest first: a walk of idx_orders_receipts_tenant_amount (a customer's idx_orders_receipts_customer_amount, an order's idx_orders_receipts_order_amount, the rare statuses' idx_orders_receipts_rare_amount); the date range is residual here.
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_num)::bigint AS amount_paise, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (sqlc.narg(received_from)::date IS NULL OR s.received_on >= sqlc.narg(received_from)::date)
            AND (sqlc.narg(received_to)::date IS NULL OR s.received_on <= sqlc.narg(received_to)::date)
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
                 AND    (amount_paise, id) < (c.amount_paise, c.id)
                 ORDER  BY amount_paise DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (sqlc.narg(received_from)::date IS NULL OR s.received_on >= sqlc.narg(received_from)::date)
            AND (sqlc.narg(received_to)::date IS NULL OR s.received_on <= sqlc.narg(received_to)::date)
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
                 AND    (amount_paise, id) < (w.amount_paise, w.id)
                 ORDER  BY amount_paise DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.received_on, t.amount_paise, t.customer_lead_id, t.order_id, t.method, t.status, t.number_key, t.reference, t.reference_key,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: WalkReceiptsByAmountAscBatch :batchmany
-- The receipts list by the amount, smallest first (see WalkReceiptsByAmountDesc).
WITH RECURSIVE walk AS (
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_num)::bigint AS amount_paise, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (sqlc.narg(received_from)::date IS NULL OR s.received_on >= sqlc.narg(received_from)::date)
            AND (sqlc.narg(received_to)::date IS NULL OR s.received_on <= sqlc.narg(received_to)::date)
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
                 AND    (amount_paise, id) > (c.amount_paise, c.id)
                 ORDER  BY amount_paise ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.received_on, x.amount_paise, x.customer_lead_id, x.order_id, x.method, x.status, x.number_key, x.reference, x.reference_key, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((cardinality(sqlc.arg(statuses)::text[]) = 0 OR s.status = ANY(sqlc.arg(statuses)::text[]))
            AND (cardinality(sqlc.arg(methods)::text[]) = 0 OR s.method = ANY(sqlc.arg(methods)::text[]))
            AND (sqlc.narg(received_from)::date IS NULL OR s.received_on >= sqlc.narg(received_from)::date)
            AND (sqlc.narg(received_to)::date IS NULL OR s.received_on <= sqlc.narg(received_to)::date)
            AND (NOT sqlc.arg(restrict_leads)::boolean OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(lead_ids)::uuid[]), false))
            AND (sqlc.narg(customer)::uuid IS NULL OR s.customer_lead_id = sqlc.narg(customer)::uuid)
            AND (NOT sqlc.arg(searching)::boolean
                 OR (s.number_key >= sqlc.arg(number_prefix)::text AND s.number_key < sqlc.arg(number_prefix)::text || chr(1114111))
                 OR (s.reference <> '' AND s.reference_key >= sqlc.arg(reference_prefix)::text AND s.reference_key < sqlc.arg(reference_prefix)::text || chr(1114111))
                 OR COALESCE(s.customer_lead_id = ANY(sqlc.arg(search_lead_ids)::uuid[]), false))), false)::boolean AS matched
             FROM (
                 SELECT id, received_on, amount_paise, customer_lead_id, order_id, method, status, number_key, reference, reference_key
                 FROM   orders.receipts
                 WHERE  tenant_id = sqlc.arg(walk_tenant)::uuid
             AND    (sqlc.arg(walk)::text <> 'customer' OR customer_lead_id = sqlc.narg(customer)::uuid)
             AND    (sqlc.arg(walk)::text <> 'order' OR order_id = sqlc.narg(for_order)::uuid)
             AND    (sqlc.arg(walk)::text <> 'rare' OR status IN ('cancelled', 'pending', 'held'))
                 AND    (amount_paise, id) > (w.amount_paise, w.id)
                 ORDER  BY amount_paise ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.received_on, t.amount_paise, t.customer_lead_id, t.order_id, t.method, t.status, t.number_key, t.reference, t.reference_key,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));
-- END generated
