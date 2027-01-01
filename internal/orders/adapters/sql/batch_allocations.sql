-- Orders module: the batches Inventory holds for an order (sales rules W1). Tenant scoping via RLS.

-- name: SupersedeOrderBatchAllocations :exec
-- Ends the rows of the order's earlier reservations; the request being stored keeps its own rows current.
UPDATE orders.order_batch_allocations
SET    superseded_at = sqlc.arg('superseded_at')
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    order_id = sqlc.arg('order_id')
AND    superseded_at IS NULL
AND    reservation_request_id <> sqlc.arg('reservation_request_id');

-- name: InsertOrderBatchAllocations :exec
-- One row per batch of one reservation request, in one statement; a request stored again adds nothing.
INSERT INTO orders.order_batch_allocations (
    tenant_id, reservation_request_id, order_id, product_id, batch_id, quantity,
    batch_number, manufacturer_name, expiry_month, manufactured_on, mrp_paise, reserved_at, created_by_membership_id
)
SELECT sqlc.arg('tenant_id')::uuid, sqlc.arg('reservation_request_id')::uuid, sqlc.arg('order_id')::uuid,
       a.product_id, a.batch_id, a.quantity, a.batch_number, a.manufacturer_name, a.expiry_month, a.manufactured_on, a.mrp_paise,
       sqlc.arg('reserved_at')::timestamptz, sqlc.arg('created_by_membership_id')::uuid
FROM   ROWS FROM (
           unnest(sqlc.arg('product_ids')::uuid[]), unnest(sqlc.arg('batch_ids')::uuid[]), unnest(sqlc.arg('quantities')::bigint[]),
           unnest(sqlc.arg('batch_numbers')::text[]), unnest(sqlc.arg('manufacturer_names')::text[]), unnest(sqlc.arg('expiry_months')::text[]),
           unnest(sqlc.arg('manufactured_ons')::date[]), unnest(sqlc.arg('mrps')::bigint[])
       ) AS a(product_id, batch_id, quantity, batch_number, manufacturer_name, expiry_month, manufactured_on, mrp_paise)
ON CONFLICT (tenant_id, reservation_request_id, batch_id) DO NOTHING;

-- name: ListCurrentOrderBatchAllocations :many
-- The batches of the order's current reservation request, first expiry first; reads the primary key's prefix.
SELECT product_id, batch_id, quantity, batch_number, manufacturer_name, expiry_month, manufactured_on, mrp_paise
FROM   orders.order_batch_allocations
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    reservation_request_id = sqlc.arg('reservation_request_id')
AND    order_id = sqlc.arg('order_id')
AND    superseded_at IS NULL
ORDER  BY product_id, expiry_month, batch_id;
