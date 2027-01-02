-- Write-off vouchers (migration 20261130030001). Append-only.

-- name: InsertWriteOff :exec
INSERT INTO orders.write_offs (
    id, tenant_id, order_id, invoice_id, number_seq, amount_paise, reason,
    approval_request_id, created_by_membership_id, issued_at, reverses_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: ListWriteOffsByOrder :many
-- One keyset page of an order's write-offs, oldest first: the rows after the cursor (issued_at, id),
-- read from idx_orders_write_offs_tenant_order. The first page passes the lowest cursor.
SELECT w.id, w.tenant_id, w.order_id, w.invoice_id, w.number_seq, w.amount_paise, w.reason,
       w.approval_request_id, w.created_by_membership_id, w.issued_at, w.reverses_id, r.id AS reversed_by_id
FROM   orders.write_offs w
LEFT   JOIN orders.write_offs r ON r.tenant_id = w.tenant_id AND r.reverses_id = w.id
WHERE  w.tenant_id = sqlc.arg('tenant_id') AND w.order_id = sqlc.arg('order_id')
AND    (w.issued_at, w.id) > (sqlc.arg('cursor_issued_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY w.issued_at, w.id
LIMIT  sqlc.arg('limit');

-- name: GetWriteOffByID :one
SELECT w.id, w.tenant_id, w.order_id, w.invoice_id, w.number_seq, w.amount_paise, w.reason,
       w.approval_request_id, w.created_by_membership_id, w.issued_at, w.reverses_id, r.id AS reversed_by_id
FROM   orders.write_offs w
LEFT   JOIN orders.write_offs r ON r.tenant_id = w.tenant_id AND r.reverses_id = w.id
WHERE  w.tenant_id = sqlc.arg('tenant_id') AND w.id = sqlc.arg('id');

-- name: CountWriteOffsByOrder :one
-- How many write-offs the order has (writeoff.MaxPerInvoice): read under the order lock, so final.
SELECT count(*)::int AS n
FROM   orders.write_offs
WHERE  tenant_id = sqlc.arg('tenant_id') AND order_id = sqlc.arg('order_id');
