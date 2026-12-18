-- Orders module — the reads behind the Home summary (web contract A-1). Read-only,
-- tenant-scoped by RLS and by the tenant_id predicate. Every statement is bounded: a
-- one-month window, a state queue (the open pipeline), or a LIMIT of a handful.
-- The lead restriction is the caller's scope (ADR 0075/0076): restrict_leads false is
-- the whole company, true limits to orders of the given customer leads.

-- name: HomeOrderStateCounts :many
-- Orders placed in [placed_from, placed_to) by state: the month's orders first (one range
-- of idx_orders_orders_tenant_created), then counted. As one grouped read, the generic
-- plan (which prices the company at 1 / n_distinct(tenant_id), a few rows beside the long
-- tail of small companies) took idx_orders_orders_tenant_state_created for its order by
-- state and read the company's whole history with the month as an index filter. The month
-- is materialised so the count is over the month, whatever order it comes in.
WITH placed AS MATERIALIZED (
    SELECT state
    FROM   orders.orders
    WHERE  tenant_id = sqlc.arg('tenant_id')
    AND    created_at >= sqlc.arg('placed_from')::timestamptz
    AND    created_at <  sqlc.arg('placed_to')::timestamptz
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
)
SELECT state, count(*)::bigint AS orders
FROM   placed
GROUP  BY state;

-- name: HomeQueues :many
-- The queues of the open pipeline (confirmed, packed, invoiced, dispatched ...): for each
-- asked state its size, how many are older than the cut-off, and its oldest per_state
-- orders, in ONE statement. One range of idx_orders_orders_tenant_state_created per asked
-- state (the company checked inside each probe): the open pipeline is small by nature (an
-- order leaves it when it completes), so the read is bounded by the company's live work,
-- never its history. As `state = ANY($states)` over the company, the generic plan (the
-- company priced at a few rows beside the long tail of small companies) walked the
-- narrowest company-led index, uq_orders_orders_tenant_number, over every order the
-- company ever placed.
-- The queues are the pipeline's states (the ones the CASE below dates); the literal list is the predicate
-- of idx_orders_orders_tenant_pipeline, which only this statement can read: a rep's queue fixes the company,
-- the state and the scope's leads in its index condition, so it reads the scope's orders in the state, never
-- its history (lane ST fix round 1, migration 20261214400005). Another state would answer
-- nothing, so the adapter (HomeFacts.Queues) refuses it before this statement runs.
SELECT q.id, q.number_seq, q.customer_lead_id, q.state, q.grand_total_paise, q.item_count, q.at, q.total, q.over_cutoff
FROM   (SELECT DISTINCT unnest(sqlc.arg('states')::text[]) AS state) s
CROSS  JOIN LATERAL (
    SELECT id, number_seq, customer_lead_id, state, grand_total_paise,
           jsonb_array_length(confirmed_items)::bigint AS item_count,
           at,
           (count(*) OVER ())::bigint AS total,
           (count(*) FILTER (WHERE at < sqlc.arg('cutoff')::timestamptz) OVER ())::bigint AS over_cutoff,
           row_number() OVER (ORDER BY at, id) AS rn
    FROM (
        SELECT o.id, o.number_seq, o.customer_lead_id, o.state, o.grand_total_paise, o.confirmed_items,
               (CASE o.state
                    WHEN 'confirmed'  THEN COALESCE(o.confirmed_at, o.created_at)
                    WHEN 'packed'     THEN COALESCE(o.packed_at, o.created_at)
                    WHEN 'invoiced'   THEN COALESCE(o.invoiced_at, o.created_at)
                    WHEN 'dispatching' THEN COALESCE(o.invoiced_at, o.created_at)
                    WHEN 'dispatched' THEN COALESCE(o.dispatched_at, o.created_at)
                    ELSE o.created_at
                END)::timestamptz AS at
        FROM   orders.orders o
        WHERE  o.tenant_id = sqlc.arg('tenant_id')::uuid
        AND    o.state = s.state
        AND    o.state IN ('confirmed', 'packed', 'invoiced', 'dispatching', 'dispatched')
        AND    (NOT sqlc.arg('restrict_leads')::boolean OR o.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    ) pipeline
) q
WHERE  q.rn <= sqlc.arg('per_state')::int
ORDER  BY q.state, q.rn;

-- name: HomeReceivablesTotals :one
-- What is owed, from the receivables projection (the rows still owed only, through
-- idx_orders_receivables_tenant_open_due): the total, the part past its due date, the ageing
-- by whole days PAST DUE (not due, 1-30, 31-60, 61-90, over 90; `today` is the business date),
-- and the distinct customers behind them. `>= 1` spells the index's predicate. Opening receivables
-- (migration 20261210040001) count like invoices. Bill-wise (plan 2 Task 11, Tally's outstanding reports): each bill
-- at its stored outstanding, net of the credit applied to it; a credit not yet applied covers no bill.
SELECT COALESCE(sum(r.outstanding_paise), 0)::bigint AS to_collect,
       (COALESCE(sum(r.outstanding_paise) FILTER (WHERE r.due_on < sqlc.arg('today')::date), 0))::bigint AS overdue,
       (COALESCE(sum(r.outstanding_paise) FILTER (WHERE r.due_on >= sqlc.arg('today')::date), 0))::bigint AS age_not_due,
       (COALESCE(sum(r.outstanding_paise) FILTER (WHERE r.due_on < sqlc.arg('today')::date AND r.due_on >= sqlc.arg('today')::date - 30), 0))::bigint AS age_1_30,
       (COALESCE(sum(r.outstanding_paise) FILTER (WHERE r.due_on < sqlc.arg('today')::date - 30 AND r.due_on >= sqlc.arg('today')::date - 60), 0))::bigint AS age_31_60,
       (COALESCE(sum(r.outstanding_paise) FILTER (WHERE r.due_on < sqlc.arg('today')::date - 60 AND r.due_on >= sqlc.arg('today')::date - 90), 0))::bigint AS age_61_90,
       (COALESCE(sum(r.outstanding_paise) FILTER (WHERE r.due_on < sqlc.arg('today')::date - 90), 0))::bigint AS age_over_90,
       (count(*))::bigint AS open_invoices,
       (count(*) FILTER (WHERE r.due_on < sqlc.arg('today')::date))::bigint AS overdue_invoices,
       (count(DISTINCT r.customer_lead_id) FILTER (WHERE r.due_on < sqlc.arg('today')::date))::bigint AS overdue_customers,
       (count(DISTINCT r.customer_lead_id) FILTER (WHERE r.due_on < sqlc.arg('today')::date - 30))::bigint AS customers_over_30
FROM   orders.receivables r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.outstanding_paise >= 1
AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]));

-- name: HomeOverdueReceivables :many
-- The longest-overdue receivables, invoices and opening receivables alike (preflight M4): the same partial
-- index, due date order, LIMIT. What a cheque in hand or at the bank already covers (outstanding <=
-- in_cheques_paise) needs no reminder: it is not here. Bill-wise, at the stored outstanding (plan 2 Task 11).
-- document_kind says which record a row opens.
SELECT r.document_kind, r.document_id, r.invoice_number, r.customer_lead_id, r.due_on, r.outstanding_paise
FROM   orders.receivables r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.outstanding_paise >= 1
AND    r.outstanding_paise > r.in_cheques_paise
AND    r.due_on < sqlc.arg('today')::date
AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
ORDER  BY r.due_on, r.document_id
LIMIT  sqlc.arg('row_limit');


-- name: HomeCollectedByDay :many
-- What came in per business day over the window: the receipts (plan 2 Task 11), not cancelled, by the day received
-- (received_on in [received_on_from, received_on_to), a short range of idx_orders_receipts_tenant_date), and the
-- payments over [received_from, received_to) (a short range of idx_orders_payments_tenant_received): the money of a
-- cheque that cleared, and the hand payments still recorded on an order. A cheque that comes back after it cleared
-- (`cheque_return`) takes its money back on the day it came back, so it counts negative that day. Not collections:
-- order refunds and advance refunds (and their reversals, never read here), and an order transfer (a cancelled order's
-- money moved onto the customer's account: its `transfer_out` payment and its `order_transfer` receipt, F21), whose
-- money came in once, as what it moves.
-- The business day comes from the one Go conversion (expiry.DayStart / expiry.BusinessDay at
-- the commerce policy's offset, the conversion of the orders list's placed days too):
-- day_zero is the first instant of the business day received_on_from, and a payment's day is the whole days
-- since it (a fixed UTC offset has 24-hour days); a receipt's day is its date less received_on_from. No timestamptz is
-- cast to a date, so the database session's TimeZone never matters (review RG1-I5).
-- The receipts arm sums each day inside the arm (fix round, review M1): a walk of idx_orders_receipts_tenant_date
-- feeds that grouping in index order with no Sort, which keeps a generic plan off the customers' indexes
-- (cancelled receipts and order transfers are a residual of the window's few rows: one index on the received date serves the list and the Home); the reader plans it as any other read.
SELECT x.day_index, sum(x.paise)::bigint AS paise
FROM (
    SELECT (floor(extract(epoch FROM (p.received_at - sqlc.arg('day_zero')::timestamptz)) / 86400))::int AS day_index,
           CASE WHEN p.kind = 'cheque_return' THEN -p.amount_paise ELSE p.amount_paise END AS paise
    FROM   orders.payments p
    WHERE  p.tenant_id = sqlc.arg('tenant_id')
    AND    p.kind NOT IN ('refund', 'transfer_out')
    AND    p.received_at >= sqlc.arg('received_from')::timestamptz
    AND    p.received_at <  sqlc.arg('received_to')::timestamptz
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR EXISTS (
               SELECT 1 FROM orders.orders o
               WHERE  o.tenant_id = p.tenant_id AND o.id = p.order_id
               AND    o.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[])))
    UNION ALL
    SELECT (c.received_on - sqlc.arg('received_on_from')::date)::int AS day_index, c.paise
    FROM   (SELECT r.received_on, sum(r.amount_paise)::bigint AS paise
            FROM   orders.receipts r
            WHERE  r.tenant_id = sqlc.arg('tenant_id')
            AND    r.cancelled_at IS NULL
            AND    r.method <> 'order_transfer'
            AND    r.received_on >= sqlc.arg('received_on_from')::date
            AND    r.received_on <  sqlc.arg('received_on_to')::date
            AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
            GROUP  BY r.received_on) c
) x
GROUP  BY 1
ORDER  BY 1;

-- name: HomeRecentPayments :many
-- The newest money received in the whole company (plan 2 Task 11): receipts (not cancelled, not an order transfer)
-- and payments (not a refund, a returned cheque or a transfer out), in ONE order (F28): the business day (a receipt's
-- received_on; a payment's received_at as whole days since day_zero, the first instant of the business day first_day),
-- then the instant (a receipt's creation, a payment's received_at), then the id. A receipt's instant within its day is its id: receipt ids are UUIDv7 minted with created_at, so the arm orders by (received_on, id), the one index idx_orders_receipts_tenant_date serves (owner, AC3b fix wave). Each arm walks its index in that
-- order, bounded in its own subquery (ORDER BY + LIMIT): the payments through idx_orders_payments_tenant_received
-- (newest first, then a primary-key lookup of each of the few orders for its customer: a load-bearing fence pinned by
-- the Home plan gate, as with a plain join the planner may drive from the company's orders and sort all of its
-- payments), the receipts through idx_orders_receipts_tenant_date backwards. The merge sorts at most 2 x row_limit
-- rows. day_index counts from first_day; the reader turns it back into the date.
SELECT x.id, x.customer_lead_id, x.amount_paise, x.day_index, x.at
FROM (
    SELECT p.id, o.customer_lead_id, p.amount_paise,
           (floor(extract(epoch FROM (p.received_at - sqlc.arg('day_zero')::timestamptz)) / 86400))::int AS day_index,
           p.received_at AS at
    FROM   (SELECT w.id, w.tenant_id, w.order_id, w.amount_paise, w.received_at
            FROM   orders.payments w
            WHERE  w.tenant_id = sqlc.arg('tenant_id')
            AND    w.kind NOT IN ('refund', 'cheque_return', 'transfer_out')
            ORDER  BY w.received_at DESC, w.id DESC
            LIMIT  sqlc.arg('row_limit')) p
    JOIN   orders.orders o ON o.tenant_id = p.tenant_id AND o.id = p.order_id
    UNION ALL
    SELECT c.id, c.customer_lead_id, c.amount_paise, (c.received_on - sqlc.arg('first_day')::date)::int AS day_index, c.created_at AS at
    FROM   (SELECT w.id, w.customer_lead_id, w.amount_paise, w.received_on, w.created_at
            FROM   orders.receipts w
            WHERE  w.tenant_id = sqlc.arg('tenant_id')
            AND    w.cancelled_at IS NULL
            AND    w.method <> 'order_transfer'
            ORDER  BY w.received_on DESC, w.id DESC
            LIMIT  sqlc.arg('row_limit')) c
) x
ORDER  BY x.day_index DESC, x.at DESC, x.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: HomeRecentPaymentsOfLeads :many
-- The same list for a restricted scope: for each of the caller's customer leads, its newest row_limit payments
-- (idx_orders_payments_customer_received: a payment names its order's customer, migration 20261217010015) and its newest
-- row_limit receipts (idx_orders_receipts_customer_date, walked backwards: a receipt's id is a UUIDv7 minted with its created_at, so within a day id order is creation order; cancelled receipts and order transfers are a residual), each walked in the list's order (newest first) and stopped
-- at its LIMIT (fix round, review M6: the payments arm once read each lead's orders and all their payments, and sorted
-- them); then the newest row_limit of those, in the one order HomeRecentPayments uses (F28). Per lead, so the planner
-- can never trade it for a walk of the company's newest money filtered row by row (review RG1-I3): the cost is
-- 2 x row_limit rows a lead, never a lead's history.
SELECT x.id, x.customer_lead_id, x.amount_paise, x.day_index, x.at
FROM   unnest(sqlc.arg('lead_ids')::uuid[]) AS l(id)
CROSS  JOIN LATERAL (
    (SELECT p.id, p.customer_lead_id, p.amount_paise,
            (floor(extract(epoch FROM (p.received_at - sqlc.arg('day_zero')::timestamptz)) / 86400))::int AS day_index,
            p.received_at AS at
     FROM   orders.payments p
     WHERE  p.tenant_id = sqlc.arg('tenant_id')
     AND    p.customer_lead_id = l.id
     AND    p.kind NOT IN ('refund', 'cheque_return', 'transfer_out')
     ORDER  BY p.received_at DESC, p.id DESC
     LIMIT  sqlc.arg('row_limit'))
    UNION ALL
    (SELECT c.id, c.customer_lead_id, c.amount_paise, (c.received_on - sqlc.arg('first_day')::date)::int AS day_index, c.created_at AS at
     FROM   orders.receipts c
     WHERE  c.tenant_id = sqlc.arg('tenant_id')
     AND    c.customer_lead_id = l.id
     AND    c.cancelled_at IS NULL
     AND    c.method <> 'order_transfer'
     ORDER  BY c.received_on DESC, c.id DESC
     LIMIT  sqlc.arg('row_limit'))
) x
ORDER  BY x.day_index DESC, x.at DESC, x.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: HomeTopProducts :many
-- The best-selling products of the month: the line items of the month's orders (one range
-- of idx_orders_orders_tenant_created), quantity times the sale price, best first.
SELECT (item->>'product_id')::text AS product_id,
       (sum((item->>'quantity')::bigint * (item->>'unit_sale_paise')::bigint))::bigint AS sold_paise
FROM   orders.orders o
CROSS  JOIN LATERAL jsonb_array_elements(o.confirmed_items) AS item
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.created_at >= sqlc.arg('placed_from')::timestamptz
AND    o.created_at <  sqlc.arg('placed_to')::timestamptz
AND    o.state <> 'cancelled'
AND    (NOT sqlc.arg('restrict_leads')::boolean OR o.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
GROUP  BY 1
ORDER  BY sold_paise DESC, product_id
LIMIT  sqlc.arg('row_limit');

-- name: HomeOrderCustomers :many
-- The customer and size of the given orders (the few a Dispatch list names): a primary-key
-- lookup per id (orders_pkey), never one call per row. Under a restricted scope an order
-- outside the caller's leads is left out (review RG1-C2, defence in depth: the Dispatch
-- rows are read inside the scope already); the lead check is a filter on the one row the
-- primary key found. Driven by the ids, one probe each (the LIMIT keeps the planner from
-- flattening the probe): as `id = ANY($ids)` the generic plan sometimes walked the
-- company's idx_orders_orders_tenant_created instead (review RG1-I4).
SELECT o.id, o.customer_lead_id, o.state, o.grand_total_paise, o.item_count, o.created_at
FROM   unnest(sqlc.arg('order_ids')::uuid[]) AS x(id)
CROSS  JOIN LATERAL (
    SELECT id, customer_lead_id, state, grand_total_paise,
           jsonb_array_length(confirmed_items)::bigint AS item_count,
           created_at
    FROM   orders.orders
    WHERE  tenant_id = sqlc.arg('tenant_id')
    AND    id = x.id
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    LIMIT  1
) o;

-- name: HomeSalesBySeller :many
-- What each team member's orders of the month sold for, best first: the value of the lines
-- before tax (subtotal_paise = quantity x sale price summed), the measure HomeTopProducts uses,
-- so the team numbers and the top-products bars of one month compare (review RG1-M9).
-- The month's orders first (one range of idx_orders_orders_tenant_created), then summed per
-- seller: as one grouped read the generic plan took idx_orders_orders_tenant_seller_created
-- for its order by seller and read the company's whole history with the month as an index
-- filter (see HomeOrderStateCounts).
WITH placed AS MATERIALIZED (
    SELECT seller_membership_id, subtotal_paise
    FROM   orders.orders
    WHERE  tenant_id = sqlc.arg('tenant_id')
    AND    created_at >= sqlc.arg('placed_from')::timestamptz
    AND    created_at <  sqlc.arg('placed_to')::timestamptz
    AND    state <> 'cancelled'
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
)
SELECT seller_membership_id, (sum(subtotal_paise))::bigint AS sold_paise
FROM   placed
GROUP  BY seller_membership_id
ORDER  BY sold_paise DESC, seller_membership_id
LIMIT  sqlc.arg('row_limit');

-- name: HomeRecentOrders :many
-- The newest orders placed in the whole company: idx_orders_orders_tenant_created, newest
-- first (the walk stops at the limit).
SELECT id, number_seq, customer_lead_id, state, grand_total_paise,
       jsonb_array_length(confirmed_items)::bigint AS item_count,
       created_at
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: HomeRecentOrdersOfLeads :many
-- The same list for a restricted scope (review RG1-I3): for each of the caller's customer
-- leads its newest row_limit orders through idx_orders_orders_tenant_lead_created (a short
-- ordered walk per lead), then the newest row_limit of those. Never a walk of the company's
-- newest orders filtered row by row: a rep with few or no recent orders would read the whole
-- history to find them. At most leads x row_limit rows are read, whatever the company's size.
SELECT o.id, o.number_seq, o.customer_lead_id, o.state, o.grand_total_paise, o.item_count, o.created_at
FROM   unnest(sqlc.arg('lead_ids')::uuid[]) AS l(id)
CROSS  JOIN LATERAL (
    SELECT id, number_seq, customer_lead_id, state, grand_total_paise,
           jsonb_array_length(confirmed_items)::bigint AS item_count,
           created_at
    FROM   orders.orders
    WHERE  tenant_id = sqlc.arg('tenant_id')
    AND    customer_lead_id = l.id
    ORDER  BY created_at DESC, id DESC
    LIMIT  sqlc.arg('row_limit')
) o
ORDER  BY o.created_at DESC, o.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: HomeSalesBySellerBilled :many
-- The "billed" twin of HomeSalesBySeller: what each member billed in the window (invoice lines
-- less credit notes, pre-tax) from the sales ledger, inside the lead restriction. Like the booked
-- twin, every member with a row is listed, a member whose credit notes outweigh their invoices
-- (net negative) included: the two bases show the same people.
SELECT seller_membership_id, (sum(paise))::bigint AS sold_paise
FROM   orders.sales_ledger
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    occurred_at >= sqlc.arg('from_at')::timestamptz
AND    occurred_at <  sqlc.arg('to_at')::timestamptz
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
GROUP  BY seller_membership_id
ORDER  BY sold_paise DESC, seller_membership_id
LIMIT  sqlc.arg('row_limit');

-- name: HomeTopProductsBilled :many
-- The "billed" twin of HomeTopProducts: boxes' value per product from the sales ledger.
SELECT (product_id)::text AS product_id, (sum(paise))::bigint AS sold_paise
FROM   orders.sales_ledger
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    product_id IS NOT NULL
AND    occurred_at >= sqlc.arg('from_at')::timestamptz
AND    occurred_at <  sqlc.arg('to_at')::timestamptz
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
GROUP  BY product_id
ORDER  BY sold_paise DESC, product_id
LIMIT  sqlc.arg('row_limit');

-- name: HomeSalesByDayBilled :many
-- What was billed per business day over [from_at, to_at): the whole days since day_zero (the
-- first instant of a business day; a fixed UTC offset has 24-hour days), the same conversion
-- HomeCollectedByDay uses.
SELECT (floor(extract(epoch FROM (occurred_at - sqlc.arg('day_zero')::timestamptz)) / 86400))::int AS day_index,
       (sum(paise))::bigint AS paise
FROM   orders.sales_ledger
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    occurred_at >= sqlc.arg('from_at')::timestamptz
AND    occurred_at <  sqlc.arg('to_at')::timestamptz
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
GROUP  BY 1
ORDER  BY 1;

-- name: HomeSalesByDayBooked :many
-- The "booked" twin: the orders placed per business day, cancelled ones left out.
SELECT (floor(extract(epoch FROM (created_at - sqlc.arg('day_zero')::timestamptz)) / 86400))::int AS day_index,
       (sum(subtotal_paise))::bigint AS paise
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    created_at >= sqlc.arg('from_at')::timestamptz
AND    created_at <  sqlc.arg('to_at')::timestamptz
AND    state <> 'cancelled'
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
GROUP  BY 1
ORDER  BY 1;

-- name: HomeChequeTotals :one
-- The four counters of the cheques widget in ONE pass over the cheques that are in play (in hand,
-- at the bank, bounced), through idx_orders_cheques_tenant_state: what is to deposit (in hand, its
-- date has arrived and it is not stale: dated on or after fresh_from, cheque.FreshFrom in Go),
-- post-dated inside the next week, in clearing, and bounced and still open. A stale cheque is not
-- "to deposit": it can only be handed back (the register's `stale` view lists it).
-- A rep's scope is a filter in the index condition (the lead ends the index's key, migration
-- 20261214400006): the company's cheques in play are read on the index, only the scope's rows are
-- fetched, never the scope's cheque history (idx_orders_cheques_customer).
SELECT (count(*) FILTER (WHERE state = 'in_hand' AND cheque_date <= sqlc.arg('today')::date AND cheque_date >= sqlc.arg('fresh_from')::date))::bigint AS to_deposit_count,
       (COALESCE(sum(amount_paise) FILTER (WHERE state = 'in_hand' AND cheque_date <= sqlc.arg('today')::date AND cheque_date >= sqlc.arg('fresh_from')::date), 0))::bigint AS to_deposit_paise,
       (count(*) FILTER (WHERE state = 'in_hand' AND cheque_date > sqlc.arg('today')::date AND cheque_date <= sqlc.arg('week_end')::date))::bigint AS post_dated_count,
       (COALESCE(sum(amount_paise) FILTER (WHERE state = 'in_hand' AND cheque_date > sqlc.arg('today')::date AND cheque_date <= sqlc.arg('week_end')::date), 0))::bigint AS post_dated_paise,
       (count(*) FILTER (WHERE state = 'deposited'))::bigint AS in_clearing_count,
       (COALESCE(sum(amount_paise) FILTER (WHERE state = 'deposited'), 0))::bigint AS in_clearing_paise,
       (count(*) FILTER (WHERE state = 'bounced'))::bigint AS bounced_count,
       (COALESCE(sum(amount_paise) FILTER (WHERE state = 'bounced'), 0))::bigint AS bounced_paise
FROM   orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    state IN ('in_hand', 'deposited', 'bounced')
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]));

-- name: HomeFirstChequeToDeposit :many
-- The in-hand cheque that has waited longest since its date and is not stale, through the partial
-- index on in-hand cheques by date walked in order from fresh_from (no sort): the row the "cheques to
-- deposit" kind shows. One bound only (a two-sided range let the generic plan sort): the earliest fresh
-- cheque is to deposit when it is dated on or before today, which the adapter checks (the caller asks
-- only when the counters say there is one).
-- A rep's scope walks idx_orders_cheques_tenant_state instead, in the same order: the in-hand state, the
-- date and the scope's leads in its condition (migration 20261214400006).
SELECT id, customer_lead_id, cheque_number, drawee_bank, cheque_date, amount_paise
FROM   orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    state = 'in_hand'
AND    cheque_date >= sqlc.arg('fresh_from')::date
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
ORDER  BY cheque_date, id
LIMIT  1;

-- name: HomeLatestOpenBounce :many
-- The open bounced cheque with the latest date, through idx_orders_cheques_tenant_state walked in its own
-- order (no sort): the owner Home's "cheques bounced" row (its count and total are HomeChequeTotals').
SELECT id, customer_lead_id, cheque_number, drawee_bank, cheque_date, amount_paise
FROM   orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    state = 'bounced'
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
ORDER  BY cheque_date DESC, id DESC
LIMIT  1;

-- name: HomeChequeNoticesDue :many
-- Bounced cheques whose open Section 138 return has no demand notice yet and whose 30 days have not run
-- out (memo + 30 >= today: a lapsed notice window is not "due" for ever), the longest-waiting first, and
-- how many there are (window count over the matches: the set is the bounced cheques, a handful). A
-- settled bounce is state `settled`, so it is not here. The open bounces are read through
-- idx_orders_cheques_tenant_state, then each one's current return by its unique key (a LATERAL with
-- LIMIT 1, so the planner does not turn it into a walk over every return of the company once the memo
-- window narrows them).
SELECT c.id, c.customer_lead_id, c.cheque_number, r.memo_received_on,
       (count(*) OVER ())::bigint AS total
FROM   orders.cheques c
CROSS  JOIN LATERAL (
         SELECT x.memo_received_on, x.s138_eligible, x.notice_sent_on
         FROM   orders.cheque_returns x
         WHERE  x.tenant_id = c.tenant_id AND x.cheque_id = c.id AND x.presentation = c.presentations
         LIMIT  1) r
WHERE  c.tenant_id = sqlc.arg('tenant_id')
AND    c.state = 'bounced'
AND    r.s138_eligible
AND    r.notice_sent_on IS NULL
AND    r.memo_received_on >= sqlc.arg('today')::date - 30
AND    (NOT sqlc.arg('restrict_leads')::boolean OR c.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
ORDER  BY r.memo_received_on, c.id
LIMIT  1;
