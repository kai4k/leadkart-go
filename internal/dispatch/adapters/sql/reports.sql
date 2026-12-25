-- Dispatch reports (PBI-35).

-- name: ListDispatchRegister :many
-- The notes created in the period, oldest first. restricted binds the caller's orders lead scope.
-- late_only is a superset (late by instant); the query handler decides by business day.
SELECT id, order_id, customer_lead_id, status, carrier_name, docket_number, box_count, weight_grams,
       created_at, packed_at, dispatched_at, delivered_at, expected_delivery_at
FROM   dispatch.consignment_notes
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    created_at >= sqlc.arg('created_from')::timestamptz
AND    created_at < sqlc.arg('created_before')::timestamptz
AND    (NOT sqlc.arg('restricted')::boolean OR customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
AND    (sqlc.arg('carrier')::text = '' OR carrier_name = sqlc.arg('carrier')::text)
AND    (sqlc.arg('status')::text = '' OR status = sqlc.arg('status')::text)
AND    (NOT sqlc.arg('late_only')::boolean OR (status <> 'withdrawn' AND coalesce(delivered_at, sqlc.arg('now')::timestamptz) > expected_delivery_at))
ORDER  BY created_at, id
LIMIT  sqlc.arg('row_limit');
