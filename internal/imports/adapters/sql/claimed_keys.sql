-- name: InsertClaimedKeys :execrows
-- One chunk's claims, one statement (ADR 0080: never COPY under RLS). A key already there is left
-- alone (ON CONFLICT DO NOTHING): the projection adds a key once, and a redelivered or racing claim
-- is no error. The caller sorts the arrays by (kind, source_key), so two applies never deadlock.
INSERT INTO imports.claimed_keys (tenant_id, kind, source_key, record_id)
SELECT sqlc.arg('tenant_id'), k.kind, k.source_key, k.record_id
FROM   (SELECT unnest(sqlc.arg(kinds)::text[]) AS kind,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key,
               unnest(sqlc.arg(record_ids)::uuid[]) AS record_id) AS k
ON CONFLICT (tenant_id, kind, source_key) DO NOTHING;

-- name: ListClaimedKeys :many
-- The claimed keys of one kind among a chunk's holds (primary key lookups).
SELECT tenant_id, kind, source_key, record_id, created_at
FROM   imports.claimed_keys
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    kind = sqlc.arg('kind')
AND    source_key = ANY(sqlc.arg('source_keys')::text[]);
