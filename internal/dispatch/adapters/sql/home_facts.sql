-- Dispatch module — the reads behind the Home summary (web contract A-1). Read-only,
-- tenant-scoped by RLS and by the tenant_id predicate. Each statement reads only the OPEN
-- notes (pending, dispatching, dispatch_failed, dispatched, in transit): delivered and failed notes, the bulk of the
-- history, are never what a Home row shows.
--
-- The scope (review RG1-C2, ADR 0076 N-9): a note follows the lead scope of its order, the
-- binding of the dispatch list (C-3). The note carries its order's customer lead
-- (customer_lead_id, RG2-I2), so a restricted scope binds its lead ids in Dispatch's own
-- statement, like the C-3 list: no order lookup. Two statements per read, never one
-- `NOT $restrict OR ...` catch-all (a generic plan could not use the lead index behind it).
-- The whole company reads its open notes through idx_cn_tenant_status_created. A scope reads
-- either the company's open notes through it, filtered by lead (bounded by the open queue), or
-- the scope's notes through idx_cn_tenant_lead_created (bounded by the scope): the planner
-- breaks that tie per statistics, and the plan gate allows exactly those two, custom and generic.

-- name: HomeDispatchCounts :one
-- What waits to be sent (a note still pending, being dispatched, or whose last attempt failed) and what is on the road, with how many of each are late: a waiting
-- note is late once it has waited past send_cutoff, a note on the road once its expected
-- delivery date is before now. The whole company.
SELECT (count(*) FILTER (WHERE status IN ('pending', 'dispatching', 'dispatch_failed')))::bigint AS to_send,
       (count(*) FILTER (WHERE status IN ('pending', 'dispatching', 'dispatch_failed') AND created_at < sqlc.arg('send_cutoff')::timestamptz))::bigint AS to_send_over,
       (count(*) FILTER (WHERE status IN ('dispatched', 'in_transit')))::bigint AS on_road,
       (count(*) FILTER (WHERE status IN ('dispatched', 'in_transit') AND expected_delivery_at < sqlc.arg('now')::timestamptz))::bigint AS late
FROM   dispatch.consignment_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status IN ('pending', 'dispatching', 'dispatch_failed', 'dispatched', 'in_transit');

-- name: HomeDispatchCountsOfLeads :one
-- HomeDispatchCounts inside a restricted scope: the notes of the given customer leads.
SELECT (count(*) FILTER (WHERE status IN ('pending', 'dispatching', 'dispatch_failed')))::bigint AS to_send,
       (count(*) FILTER (WHERE status IN ('pending', 'dispatching', 'dispatch_failed') AND created_at < sqlc.arg('send_cutoff')::timestamptz))::bigint AS to_send_over,
       (count(*) FILTER (WHERE status IN ('dispatched', 'in_transit')))::bigint AS on_road,
       (count(*) FILTER (WHERE status IN ('dispatched', 'in_transit') AND expected_delivery_at < sqlc.arg('now')::timestamptz))::bigint AS late
FROM   dispatch.consignment_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[])
AND    status IN ('pending', 'dispatching', 'dispatch_failed', 'dispatched', 'in_transit');

-- name: HomeRoadRows :many
-- The notes on the road, the earliest expected delivery first (the late ones lead; notes
-- with no date last). The whole company.
SELECT id, order_id, customer_lead_id, carrier_name, docket_number, box_count, expected_delivery_at, dispatched_at, created_at
FROM   dispatch.consignment_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status IN ('dispatched', 'in_transit')
ORDER  BY expected_delivery_at ASC NULLS LAST, id
LIMIT  sqlc.arg('row_limit');

-- name: HomeRoadRowsOfLeads :many
-- HomeRoadRows inside a restricted scope: the notes of the given customer leads.
SELECT id, order_id, customer_lead_id, carrier_name, docket_number, box_count, expected_delivery_at, dispatched_at, created_at
FROM   dispatch.consignment_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[])
AND    status IN ('dispatched', 'in_transit')
ORDER  BY expected_delivery_at ASC NULLS LAST, id
LIMIT  sqlc.arg('row_limit');

-- name: HomeWaitingRows :many
-- The notes waiting to be sent (pending, dispatching or dispatch_failed), the oldest first. The whole company.
SELECT id, order_id, customer_lead_id, carrier_name, docket_number, box_count, expected_delivery_at, dispatched_at, created_at
FROM   dispatch.consignment_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status IN ('pending', 'dispatching', 'dispatch_failed')
ORDER  BY created_at, id
LIMIT  sqlc.arg('row_limit');

-- name: HomeWaitingRowsOfLeads :many
-- HomeWaitingRows inside a restricted scope: the notes of the given customer leads.
SELECT id, order_id, customer_lead_id, carrier_name, docket_number, box_count, expected_delivery_at, dispatched_at, created_at
FROM   dispatch.consignment_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[])
AND    status IN ('pending', 'dispatching', 'dispatch_failed')
ORDER  BY created_at, id
LIMIT  sqlc.arg('row_limit');
