-- Gap-free QT-/SO- numbering (LB-8). The allocator runs this one statement inside the document's own
-- transaction: the upsert takes the (tenant, kind) row lock, so concurrent creates of one kind queue
-- behind each other until the first commits, and a rollback undoes the increment.

-- name: AllocateDocumentNumber :one
INSERT INTO orders.document_number_sequences AS s (tenant_id, kind, last_used)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('kind'), 1)
ON CONFLICT (tenant_id, kind) DO UPDATE SET last_used = s.last_used + 1
RETURNING last_used;
