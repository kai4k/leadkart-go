-- The dispatch-request ledger (migration 20261212090002): Orders' decision per dispatch attempt.

-- name: InsertDispatchRequest :exec
INSERT INTO orders.dispatch_requests (
    tenant_id, id, order_id, consignment_note_id, status, reason, items, created_by_membership_id, decided_at, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: GetDispatchRequest :one
SELECT tenant_id, id, order_id, consignment_note_id, status, reason, items, created_by_membership_id, decided_at, updated_at
FROM   orders.dispatch_requests
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetDispatchRequestForUpdate :one
SELECT tenant_id, id, order_id, consignment_note_id, status, reason, items, created_by_membership_id, decided_at, updated_at
FROM   orders.dispatch_requests
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR UPDATE;

-- name: UpdateDispatchRequest :exec
UPDATE orders.dispatch_requests
SET    status = $3, reason = $4, decided_at = $5, updated_at = $6
WHERE  tenant_id = $1 AND id = $2;
