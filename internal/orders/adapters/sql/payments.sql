-- Orders module — Payment queries (BRD §6.4). Append-only. Tenant scoping
-- via RLS. A payment is against an order or an opening receivable, exactly one
-- (orders_payments_one_target_check).

-- name: InsertPayment :exec
INSERT INTO orders.payments (
    id, tenant_id, order_id, opening_receivable_id, kind, method, amount_paise,
    external_reference, notes, received_at, recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation
) VALUES (
    $1, $2, $3, $4, $5, $6, $7,
    $8, $9, $10, $11, $12, $13, $14
);

-- name: GetPaymentByID :one
SELECT id, tenant_id, order_id, kind, method, amount_paise,
       external_reference, notes, received_at, recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation,
       opening_receivable_id
FROM   orders.payments
WHERE  id = $1;

-- name: ListPaymentsByOrder :many
SELECT id, tenant_id, order_id, kind, method, amount_paise,
       external_reference, notes, received_at, recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation,
       opening_receivable_id
FROM   orders.payments
WHERE  order_id = $1
ORDER  BY received_at, id;

-- name: ListPaymentsByOpeningReceivable :many
-- An opening's receipts in receipt order (idx_orders_payments_tenant_opening_received).
SELECT id, tenant_id, order_id, kind, method, amount_paise,
       external_reference, notes, received_at, recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation,
       opening_receivable_id
FROM   orders.payments
WHERE  tenant_id             = sqlc.arg('tenant_id')
AND    opening_receivable_id = sqlc.arg('opening_receivable_id')
ORDER  BY received_at, id;
