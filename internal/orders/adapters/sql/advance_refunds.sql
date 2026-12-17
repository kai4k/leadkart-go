-- Orders module — advance refunds (migration 20261217010001; apply-credit spec 2026-12-14): money on a receipt's account
-- paid back to the customer (RFD-0001), and the reversal of a wrong one (an unnumbered row naming it, reverses_id,
-- unique per company). Append-only: the application role may only SELECT and INSERT (20261217010002). A row is customer
-- money: written only under the customer's money lock, which the adapter checks. RLS scopes every read to the company;
-- the reads key on tenant_id too.

-- name: InsertAdvanceRefund :exec
INSERT INTO orders.advance_refunds (
    id, tenant_id, number_seq, customer_lead_id, receipt_id, order_id, amount_paise, method, reference, paid_on, notes,
    reverses_id, reason, created_at, created_by_membership_id, operator_person_id
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.narg('number_seq'), sqlc.arg('customer_lead_id'), sqlc.arg('receipt_id'),
    sqlc.narg('order_id'), sqlc.arg('amount_paise'), sqlc.arg('method'), sqlc.arg('reference'), sqlc.arg('paid_on'), sqlc.arg('notes'),
    sqlc.narg('reverses_id'), sqlc.arg('reason'), sqlc.arg('created_at'), sqlc.narg('created_by_membership_id'),
    sqlc.narg('operator_person_id')
);

-- name: GetAdvanceRefund :one
-- One row by its key, with the id of the row reversing it (NULL while it stands), found through
-- uq_orders_advance_refunds_reverses.
SELECT sqlc.embed(f), r.id AS reversed_by_id
FROM   orders.advance_refunds f
LEFT   JOIN orders.advance_refunds r ON r.tenant_id = f.tenant_id AND r.reverses_id = f.id
WHERE  f.tenant_id = sqlc.arg('tenant_id')
AND    f.id        = sqlc.arg('id');

-- name: ListAdvanceRefundsByReceipt :many
-- A receipt's refunds and reversals, oldest first: idx_orders_advance_refunds_receipt walked backward (its order is
-- created_at DESC, id DESC), so no sort; each row probes its reversal through uq_orders_advance_refunds_reverses.
SELECT sqlc.embed(f), (SELECT r.id FROM orders.advance_refunds r WHERE r.tenant_id = f.tenant_id AND r.reverses_id = f.id) AS reversed_by_id
FROM   orders.advance_refunds f
WHERE  f.tenant_id  = sqlc.arg('tenant_id')
AND    f.receipt_id = sqlc.arg('receipt_id')
ORDER  BY f.created_at, f.id;

-- name: ListAdvanceRefundsByOrder :many
-- The refunds and reversals a cancelled order's choice made, through idx_orders_advance_refunds_order, whose predicate
-- this spells; each row probes its reversal through uq_orders_advance_refunds_reverses. An order makes a handful at
-- most; the adapter puts them oldest first.
SELECT sqlc.embed(f), (SELECT r.id FROM orders.advance_refunds r WHERE r.tenant_id = f.tenant_id AND r.reverses_id = f.id) AS reversed_by_id
FROM   orders.advance_refunds f
WHERE  f.tenant_id = sqlc.arg('tenant_id')
AND    f.order_id  = sqlc.arg('order_id')
AND    f.order_id IS NOT NULL;
