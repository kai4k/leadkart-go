-- Dispatch module — the reads behind the Home summary (web contract A-1). Read-only,
-- tenant-scoped by RLS and by the tenant_id predicate. Every statement reads only the OPEN
-- notes (pending, dispatched, in transit) through idx_cn_tenant_status_created: delivered and
-- failed notes, the bulk of the history, are never touched.
--
-- The scope (review RG1-C2, ADR 0076 N-9): a note follows the lead scope of its order, the
-- binding of the dispatch list (C-3). restrict_orders false is the whole company; true keeps
-- only the notes of order_ids, the orders of the caller's leads (resolved through Orders by
-- the composition root). Restricted, the planner reads either the open statuses with the order
-- list as a filter (bounded by the company's open notes) or one probe per scope order of the
-- (tenant, order) unique key (bounded by the scope's orders, one note each); the plan gate allows
-- exactly those two, custom and generic.

-- name: HomeDispatchCounts :one
-- What waits to be sent and what is on the road, with how many of each are late: a waiting
-- note is late once it has waited past send_cutoff, a note on the road once its expected
-- delivery date is before now.
SELECT (count(*) FILTER (WHERE status = 'pending'))::bigint AS to_send,
       (count(*) FILTER (WHERE status = 'pending' AND created_at < sqlc.arg('send_cutoff')::timestamptz))::bigint AS to_send_over,
       (count(*) FILTER (WHERE status IN ('dispatched', 'in_transit')))::bigint AS on_road,
       (count(*) FILTER (WHERE status IN ('dispatched', 'in_transit') AND expected_delivery_at < sqlc.arg('now')::timestamptz))::bigint AS late
FROM   dispatch.consignment_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status IN ('pending', 'dispatched', 'in_transit')
AND    (NOT sqlc.arg('restrict_orders')::boolean OR order_id = ANY(sqlc.arg('order_ids')::uuid[]));

-- name: HomeRoadRows :many
-- The notes on the road, the earliest expected delivery first (the late ones lead; notes
-- with no date last).
SELECT id, order_id, carrier_name, docket_number, box_count, expected_delivery_at, dispatched_at, created_at
FROM   dispatch.consignment_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status IN ('dispatched', 'in_transit')
AND    (NOT sqlc.arg('restrict_orders')::boolean OR order_id = ANY(sqlc.arg('order_ids')::uuid[]))
ORDER  BY expected_delivery_at ASC NULLS LAST, id
LIMIT  sqlc.arg('row_limit');

-- name: HomeWaitingRows :many
-- The notes waiting to be sent, the oldest first.
SELECT id, order_id, carrier_name, docket_number, box_count, expected_delivery_at, dispatched_at, created_at
FROM   dispatch.consignment_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status = 'pending'
AND    (NOT sqlc.arg('restrict_orders')::boolean OR order_id = ANY(sqlc.arg('order_ids')::uuid[]))
ORDER  BY created_at, id
LIMIT  sqlc.arg('row_limit');
