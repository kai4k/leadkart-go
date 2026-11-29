-- Write-off vouchers (migration 20261130030001). Append-only.

-- name: InsertWriteOff :exec
INSERT INTO orders.write_offs (
    id, tenant_id, order_id, invoice_id, number_seq, amount_paise, reason,
    approval_request_id, created_by_membership_id, issued_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: ListWriteOffsByOrder :many
-- One keyset page of an order's write-offs, oldest first: the rows after the cursor (issued_at, id),
-- read from idx_orders_write_offs_tenant_order. The first page passes the lowest cursor.
SELECT id, tenant_id, order_id, invoice_id, number_seq, amount_paise, reason,
       approval_request_id, created_by_membership_id, issued_at
FROM   orders.write_offs
WHERE  tenant_id = sqlc.arg('tenant_id') AND order_id = sqlc.arg('order_id')
AND    (issued_at, id) > (sqlc.arg('cursor_issued_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY issued_at, id
LIMIT  sqlc.arg('limit');

-- name: CountWriteOffsByOrder :one
-- How many write-offs the order has (writeoff.MaxPerInvoice): read under the order lock, so final.
SELECT count(*)::int AS n
FROM   orders.write_offs
WHERE  tenant_id = sqlc.arg('tenant_id') AND order_id = sqlc.arg('order_id');

-- name: OutstandingOfOrder :one
-- What the order's invoice still owes, from the projection its writers keep under the order lock.
SELECT invoice_id, outstanding_paise
FROM   orders.receivables
WHERE  tenant_id = sqlc.arg('tenant_id') AND order_id = sqlc.arg('order_id');
