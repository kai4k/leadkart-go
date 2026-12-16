-- Orders module — Payment queries (BRD §6.4). Append-only. Tenant scoping
-- via RLS.

-- name: InsertPayment :exec
-- customer_lead_id is the order's customer (migration 20261215010015), copied from the order in the same statement:
-- an order's customer never changes. A plain read of the order: it takes no lock beyond the foreign key's KEY SHARE.
-- An unknown order reads no customer and leaves the nil uuid, never stored: the order's foreign key refuses the row
-- (23503 fk_orders_payments_order), so an unknown order is refused by the one constraint that names it.
INSERT INTO orders.payments (
    id, tenant_id, order_id, kind, method, amount_paise,
    external_reference, notes, received_at, recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation,
    customer_lead_id
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9, $10, $11, $12, $13,
    COALESCE((SELECT o.customer_lead_id FROM orders.orders o WHERE o.tenant_id = $2 AND o.id = $3), '00000000-0000-0000-0000-000000000000'::uuid)
);

-- name: GetPaymentByID :one
SELECT id, tenant_id, order_id, kind, method, amount_paise,
       external_reference, notes, received_at, recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation,
       customer_lead_id
FROM   orders.payments
WHERE  id = $1;

-- name: ListPaymentsByOrder :many
SELECT id, tenant_id, order_id, kind, method, amount_paise,
       external_reference, notes, received_at, recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation,
       customer_lead_id
FROM   orders.payments
WHERE  order_id = $1
ORDER  BY received_at, id;
