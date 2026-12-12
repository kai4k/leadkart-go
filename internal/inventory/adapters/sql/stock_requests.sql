-- StockRequest queries — inventory.stock_requests is the tenant-scoped, RLS-FORCE decision ledger of the
-- saga requests (design X4E). Append-only: NO UPDATE, NO DELETE query.

-- name: InsertStockRequest :exec
INSERT INTO inventory.stock_requests (id, tenant_id, kind, source_id, outcome, reason, answer, created_by_membership_id, decided_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: GetStockRequest :one
SELECT id, tenant_id, kind, source_id, outcome, reason, answer, created_by_membership_id, decided_at
FROM   inventory.stock_requests
WHERE  id = $1 AND tenant_id = $2;
