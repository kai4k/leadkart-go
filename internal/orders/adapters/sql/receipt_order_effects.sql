-- The decision ledger of a receipt cancel's order step (migration 20261215010012): how the order's step ended, written
-- once in the order's transaction, read back on a redelivery. Never updated or deleted (20261215010013).

-- name: InsertReceiptOrderEffect :exec
INSERT INTO orders.receipt_order_effects (tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('receipt_id'), sqlc.arg('order_id'), sqlc.arg('status'), sqlc.arg('reason'), sqlc.arg('order_state'),
        sqlc.arg('occurred_at'), sqlc.arg('created_by_membership_id'));

-- name: GetReceiptOrderEffect :one
-- One outcome by its key (the primary key).
SELECT tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at, created_by_membership_id
FROM   orders.receipt_order_effects
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    receipt_id = sqlc.arg('receipt_id');
