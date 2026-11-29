-- Gap-free PO-/GRN-/PB-/PAY-/DN-/JW- numbering. The allocator runs this one statement inside the
-- document's own transaction: the upsert takes the (tenant, kind) row lock, so concurrent creates of
-- one kind queue behind each other until the first commits, and a rollback undoes the increment.

-- name: AllocatePurchaseNumber :one
INSERT INTO purchase.document_counters AS s (tenant_id, kind, last_used, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('kind'), 1, sqlc.arg('created_by_membership_id'))
ON CONFLICT (tenant_id, kind) DO UPDATE SET last_used = s.last_used + 1
RETURNING last_used;
