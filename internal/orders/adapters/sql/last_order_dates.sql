-- name: ListLastOrderDates :many
-- When each lead last ordered: its newest confirmed order that was not cancelled. A lead without one has no row.
SELECT customer_lead_id, max(confirmed_at)::timestamptz AS last_ordered_at
FROM   orders.orders
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[])
  AND  confirmed_at IS NOT NULL
  AND  state <> 'cancelled'
GROUP  BY customer_lead_id;
