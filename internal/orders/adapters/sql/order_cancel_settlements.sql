-- The money side of an order's cancel (migration 20261215010001): how the settlement ended, written once under the
-- customer's money lock, read back on a redelivery and by the order read. Never updated or deleted (20261215010002).

-- name: InsertOrderCancelSettlement :exec
INSERT INTO orders.order_cancel_settlements (tenant_id, order_id, money, kept_paise, refunded_paise, settled_at, outcome,
                                             failure_reason, created_by_membership_id, operator_person_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('order_id'), sqlc.arg('money'), sqlc.arg('kept_paise'), sqlc.arg('refunded_paise'),
        sqlc.arg('settled_at'), sqlc.arg('outcome'), sqlc.arg('failure_reason'), sqlc.narg('created_by_membership_id'),
        sqlc.narg('operator_person_id'));

-- name: GetOrderCancelSettlement :one
-- One order's settlement by its key (the primary key).
SELECT tenant_id, order_id, money, kept_paise, refunded_paise, settled_at, outcome, failure_reason, created_by_membership_id,
       operator_person_id
FROM   orders.order_cancel_settlements
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    order_id  = sqlc.arg('order_id');
