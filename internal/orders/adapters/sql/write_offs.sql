-- Write-off vouchers (migration 20261130030001). Append-only.

-- name: InsertWriteOff :exec
INSERT INTO orders.write_offs (
    id, tenant_id, order_id, invoice_id, number_seq, amount_paise, reason,
    approval_request_id, issued_by_membership_id, issued_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: ListWriteOffsByOrder :many
SELECT id, tenant_id, order_id, invoice_id, number_seq, amount_paise, reason,
       approval_request_id, issued_by_membership_id, issued_at
FROM   orders.write_offs
WHERE  tenant_id = sqlc.arg('tenant_id') AND order_id = sqlc.arg('order_id')
ORDER  BY issued_at, id;

-- name: OutstandingOfOrder :one
-- What the order's invoice still owes, from the projection its writers keep under the order lock.
SELECT invoice_id, outstanding_paise
FROM   orders.receivables
WHERE  tenant_id = sqlc.arg('tenant_id') AND order_id = sqlc.arg('order_id');
