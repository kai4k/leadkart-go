-- Orders module — Payment queries (BRD §6.4). Append-only. Tenant scoping
-- via RLS.

-- name: InsertPayment :execrows
-- customer_lead_id is the order's customer (migration 20261217010015), read from the order row in the same statement:
-- an order's customer never changes. A plain read of the order: it takes no lock beyond the foreign key's KEY SHARE.
-- An unknown order selects no row, so nothing is written and the repository answers order.ErrNotFound (0 rows).
INSERT INTO orders.payments (
    id, tenant_id, order_id, kind, method, amount_paise,
    external_reference, notes, received_at, recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation,
    customer_lead_id, reverses_payment_id, correction_round
)
SELECT sqlc.arg(id), o.tenant_id, o.id, sqlc.arg(kind), sqlc.arg(method), sqlc.arg(amount_paise),
       sqlc.arg(external_reference), sqlc.arg(notes), sqlc.arg(received_at), sqlc.arg(recorded_at), sqlc.arg(recorded_by_membership_id), sqlc.arg(cheque_id), sqlc.arg(cheque_presentation),
       o.customer_lead_id, sqlc.narg(reverses_payment_id),
       -- the reversals already made of this cheque line, else of this bank reference (0 for the reference-less)
       CASE
         WHEN sqlc.arg(cheque_id)::uuid IS NOT NULL THEN
           (SELECT count(*) FROM orders.payments v
            WHERE  v.tenant_id = o.tenant_id AND v.cheque_id = sqlc.arg(cheque_id) AND v.order_id = o.id
            AND    v.cheque_presentation = sqlc.arg(cheque_presentation) AND v.reverses_payment_id IS NOT NULL)
         WHEN sqlc.arg(external_reference) <> '' THEN
           (SELECT count(*) FROM orders.payments x
            WHERE  x.tenant_id = o.tenant_id AND x.external_reference = sqlc.arg(external_reference) AND x.external_reference <> ''
            AND    EXISTS (SELECT 1 FROM orders.payments v WHERE v.tenant_id = x.tenant_id AND v.reverses_payment_id = x.id))
         ELSE 0
       END::int
FROM   orders.orders o
WHERE  o.tenant_id = sqlc.arg(tenant_id) AND o.id = sqlc.arg(order_id);

-- name: GetPaymentByID :one
SELECT id, tenant_id, order_id, kind, method, amount_paise,
       external_reference, notes, received_at, recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation,
       customer_lead_id, reverses_payment_id, correction_round
FROM   orders.payments
WHERE  id = $1;

-- name: ListPaymentsByOrder :many
SELECT id, tenant_id, order_id, kind, method, amount_paise,
       external_reference, notes, received_at, recorded_at, recorded_by_membership_id, cheque_id, cheque_presentation,
       customer_lead_id, reverses_payment_id, correction_round
FROM   orders.payments
WHERE  order_id = $1
ORDER  BY received_at, id;
