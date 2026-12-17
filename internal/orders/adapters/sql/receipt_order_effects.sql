-- The decision ledger of a receipt cancel's order step (migration 20261217010012): how the order's step ended, written
-- once in the order's transaction, read back on a redelivery. Never updated or deleted (20261217010013).

-- name: InsertReceiptOrderEffect :exec
INSERT INTO orders.receipt_order_effects (tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('receipt_id'), sqlc.arg('order_id'), sqlc.arg('status'), sqlc.arg('reason'), sqlc.arg('order_state'),
        sqlc.arg('occurred_at'), sqlc.arg('created_by_membership_id'));

-- name: GetReceiptOrderEffect :one
-- One outcome by its key (the primary key), with its dismissal when it has one (a probe of the dismissals' primary key).
SELECT e.tenant_id, e.receipt_id, e.order_id, e.status, e.reason, e.order_state, e.occurred_at, e.created_by_membership_id,
       d.dismissed_at, d.created_by_membership_id AS dismissed_by_membership_id, d.operator_person_id AS dismissed_by_operator_person_id,
       d.reason AS dismissed_reason
FROM   orders.receipt_order_effects e
LEFT   JOIN orders.receipt_effect_dismissals d ON d.tenant_id = e.tenant_id AND d.receipt_id = e.receipt_id
WHERE  e.tenant_id  = sqlc.arg('tenant_id')
AND    e.receipt_id = sqlc.arg('receipt_id');

-- name: InsertReceiptEffectDismissal :exec
-- The dismissal of a failed outcome, once (the primary key); never changed or deleted.
INSERT INTO orders.receipt_effect_dismissals (tenant_id, receipt_id, dismissed_at, created_by_membership_id, operator_person_id, reason)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('receipt_id'), sqlc.arg('dismissed_at'), sqlc.narg('created_by_membership_id'),
        sqlc.narg('operator_person_id'), sqlc.arg('reason'));

-- name: ListFailedReceiptEffectsByOrder :many
-- The failed, undismissed outcomes of the order's receipt cancels (the order read's receipt_effects), oldest first, through
-- idx_orders_receipt_order_effects_order, each with its receipt's number (a probe of the receipts' primary key). An order
-- has a handful at most.
SELECT e.receipt_id, r.number_seq, e.reason, e.order_state, e.occurred_at
FROM   orders.receipt_order_effects e
JOIN   orders.receipts r ON r.tenant_id = e.tenant_id AND r.id = e.receipt_id
WHERE  e.tenant_id = sqlc.arg('tenant_id')
AND    e.order_id  = sqlc.arg('order_id')
AND    e.status    = 'failed'
-- a dismissed notice is no longer shown here (the receipt's own history still shows it)
AND    NOT EXISTS (SELECT 1 FROM orders.receipt_effect_dismissals d WHERE d.tenant_id = e.tenant_id AND d.receipt_id = e.receipt_id)
ORDER  BY e.occurred_at, e.receipt_id;
