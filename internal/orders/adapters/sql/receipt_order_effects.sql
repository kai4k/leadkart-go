-- The decision ledger of a receipt cancel's order step (migration 20261217010012): how the order's step ended, written
-- once in the order's transaction, read back on a redelivery. Never updated or deleted (20261217010013).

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

-- name: ListFailedReceiptEffectsByOrder :many
-- The failed outcomes of the order's receipt cancels (the order read's receipt_effects), oldest first, through
-- idx_orders_receipt_order_effects_order, each with its receipt's number (a probe of the receipts' primary key). An order
-- has a handful at most.
SELECT e.receipt_id, r.number_seq, e.reason, e.order_state, e.occurred_at
FROM   orders.receipt_order_effects e
JOIN   orders.receipts r ON r.tenant_id = e.tenant_id AND r.id = e.receipt_id
WHERE  e.tenant_id = sqlc.arg('tenant_id')
AND    e.order_id  = sqlc.arg('order_id')
AND    e.status    = 'failed'
ORDER  BY e.occurred_at, e.receipt_id;
