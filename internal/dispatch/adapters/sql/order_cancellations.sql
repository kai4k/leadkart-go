-- Dispatch module — orders cancelled before their consignment note existed (apply credit plan 2 T8 review minor 3).
-- Tenant scoping is enforced by RLS. Read and written under the order's note lock (LockOrderNotes).

-- name: InsertOrderCancellation :exec
-- Records the order's cancel; a cancel already recorded is kept (a redelivery).
INSERT INTO dispatch.order_cancellations (tenant_id, order_id, reason, cancelled_at, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('order_id'), sqlc.arg('reason'), sqlc.arg('cancelled_at'), sqlc.arg('created_by_membership_id'))
ON CONFLICT (tenant_id, order_id) DO NOTHING;

-- name: ListOrderCancellations :many
-- The order's recorded cancel (a primary-key probe: zero or one row).
SELECT reason, cancelled_at, created_by_membership_id
FROM   dispatch.order_cancellations
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    order_id  = sqlc.arg('order_id');
