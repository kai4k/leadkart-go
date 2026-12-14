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
-- The whole company counts its open notes (through idx_cn_tenant_status_created or idx_cn_tenant_lead_open:
-- both read exactly those) and lists its rows through
-- the partial index of each row's statuses, in the listed order (idx_cn_tenant_road_expected,
-- idx_cn_tenant_waiting_created): bounded by its live work, never its history. A scope counts its leads'
-- open notes through idx_cn_tenant_lead_open (the company and the leads fixed) and lists its rows one lead at
-- a time, each lead's road or waiting notes in the listed order (idx_cn_tenant_lead_road,
-- idx_cn_tenant_lead_waiting; lane ST).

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
-- HomeDispatchCounts inside a restricted scope: the notes of the given customer leads, through
-- idx_cn_tenant_lead_open (the company and the leads fixed): bounded by the scope's open notes.
-- Counted per lead (one range of the index each, the company and the lead fixed), then summed: an
-- aggregate per lead is never flattened into a join. As one count over `customer_lead_id = ANY($ids)`
-- the generic plan (the company priced at a few notes beside a long tail of small companies) read
-- the company's history through idx_cn_tenant_created_keyset on some runs (lane ST). DISTINCT keeps
-- "= ANY"'s de-duplication.
SELECT COALESCE(sum(c.to_send), 0)::bigint AS to_send,
       COALESCE(sum(c.to_send_over), 0)::bigint AS to_send_over,
       COALESCE(sum(c.on_road), 0)::bigint AS on_road,
       COALESCE(sum(c.late), 0)::bigint AS late
FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS lead_id) l
CROSS  JOIN LATERAL (
    SELECT count(*) FILTER (WHERE n.status IN ('pending', 'dispatching', 'dispatch_failed')) AS to_send,
           count(*) FILTER (WHERE n.status IN ('pending', 'dispatching', 'dispatch_failed') AND n.created_at < sqlc.arg('send_cutoff')::timestamptz) AS to_send_over,
           count(*) FILTER (WHERE n.status IN ('dispatched', 'in_transit')) AS on_road,
           count(*) FILTER (WHERE n.status IN ('dispatched', 'in_transit') AND n.expected_delivery_at < sqlc.arg('now')::timestamptz) AS late
    FROM   dispatch.consignment_notes n
    WHERE  n.tenant_id = sqlc.arg('tenant_id')::uuid
    AND    n.customer_lead_id = l.lead_id
    AND    n.status IN ('pending', 'dispatching', 'dispatch_failed', 'dispatched', 'in_transit')) c;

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
-- HomeRoadRows inside a restricted scope: the notes of the given customer leads. Each lead's notes on the road
-- are read in a LATERAL through idx_cn_tenant_lead_road, the lead's road in the listed order, at most row_limit
-- of them, and the rows are the earliest of those: bounded by the scope's open notes under a custom and a
-- generic plan alike, never a walk of the company's road filtered by lead (lane ST). DISTINCT keeps "= ANY"'s
-- de-duplication.
SELECT n.id, n.order_id, n.customer_lead_id, n.carrier_name, n.docket_number, n.box_count, n.expected_delivery_at, n.dispatched_at, n.created_at
FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS lead_id) l
CROSS  JOIN LATERAL (
         SELECT c.id, c.order_id, c.customer_lead_id, c.carrier_name, c.docket_number, c.box_count, c.expected_delivery_at, c.dispatched_at, c.created_at
         FROM   dispatch.consignment_notes c
         WHERE  c.tenant_id = sqlc.arg('tenant_id')
         AND    c.customer_lead_id = l.lead_id
         AND    c.status IN ('dispatched', 'in_transit')
         ORDER  BY c.expected_delivery_at ASC NULLS LAST, c.id
         LIMIT  sqlc.arg('row_limit')) n
ORDER  BY n.expected_delivery_at ASC NULLS LAST, n.id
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
-- HomeWaitingRows inside a restricted scope: the notes of the given customer leads, read per lead through
-- idx_cn_tenant_lead_waiting as HomeRoadRowsOfLeads reads them (lane ST).
SELECT n.id, n.order_id, n.customer_lead_id, n.carrier_name, n.docket_number, n.box_count, n.expected_delivery_at, n.dispatched_at, n.created_at
FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS lead_id) l
CROSS  JOIN LATERAL (
         SELECT c.id, c.order_id, c.customer_lead_id, c.carrier_name, c.docket_number, c.box_count, c.expected_delivery_at, c.dispatched_at, c.created_at
         FROM   dispatch.consignment_notes c
         WHERE  c.tenant_id = sqlc.arg('tenant_id')
         AND    c.customer_lead_id = l.lead_id
         AND    c.status IN ('pending', 'dispatching', 'dispatch_failed')
         ORDER  BY c.created_at, c.id
         LIMIT  sqlc.arg('row_limit')) n
ORDER  BY n.created_at, n.id
LIMIT  sqlc.arg('row_limit');
