-- Orders module — the reads behind the Home summary (web contract A-1). Read-only,
-- tenant-scoped by RLS and by the tenant_id predicate. Every statement is bounded: a
-- one-month window, a state queue (the open pipeline), or a LIMIT of a handful.
-- The lead restriction is the caller's scope (ADR 0075/0076): restrict_leads false is
-- the whole company, true limits to orders of the given customer leads.

-- name: HomeOrderStateCounts :many
-- Orders placed in [placed_from, placed_to) by state: served by
-- idx_orders_orders_tenant_created (the month is a short range of that index).
SELECT state, count(*)::bigint AS orders
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    created_at >= sqlc.arg('placed_from')::timestamptz
AND    created_at <  sqlc.arg('placed_to')::timestamptz
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
GROUP  BY state;

-- name: HomePackedWaiting :many
-- The invoice queue: packed orders (no invoice yet), oldest first, with the queue's
-- size and how many of them are older than the cut-off on every row. Served by
-- idx_orders_orders_tenant_state_created (the packed set is part of the open pipeline).
SELECT id, customer_lead_id, state, grand_total_paise,
       jsonb_array_length(confirmed_items)::bigint                            AS item_count,
       COALESCE(packed_at, created_at)::timestamptz                           AS at,
       count(*) OVER ()::bigint                                               AS total,
       (count(*) FILTER (WHERE COALESCE(packed_at, created_at) < sqlc.arg('cutoff')::timestamptz) OVER ())::bigint AS over_cutoff
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    state = 'packed'
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
ORDER  BY COALESCE(packed_at, created_at), id
LIMIT  sqlc.arg('row_limit');

-- name: HomeRecentOrders :many
-- The newest orders placed: served by idx_orders_orders_tenant_created, newest first.
SELECT id, customer_lead_id, state, grand_total_paise,
       jsonb_array_length(confirmed_items)::bigint AS item_count,
       created_at
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (NOT sqlc.arg('restrict_leads')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');
