-- The order's answer to each token receipt (migration 20261217010007): written once in the order's transaction, read back
-- on a redelivery. Never updated or deleted.

-- name: InsertTokenAnswer :exec
INSERT INTO orders.order_token_answers (tenant_id, receipt_id, order_id, outcome, reason, answered_at, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('receipt_id'), sqlc.arg('order_id'), sqlc.arg('outcome'), sqlc.arg('reason'), sqlc.arg('answered_at'),
        sqlc.arg('created_by_membership_id'));

-- name: GetTokenAnswer :one
-- One answer by its key (the primary key).
SELECT tenant_id, receipt_id, order_id, outcome, reason, answered_at, created_by_membership_id
FROM   orders.order_token_answers
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    receipt_id = sqlc.arg('receipt_id');
