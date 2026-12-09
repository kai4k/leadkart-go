-- name: InsertSourceKeys :execrows
-- One chunk's claims, one statement (ADR 0080: never COPY under RLS). A key already claimed is not
-- written (ON CONFLICT DO NOTHING, also against a concurrent claim that commits first): the caller
-- compares the row count and refuses the whole claim.
INSERT INTO imports.source_keys (tenant_id, kind, source_key, record_id, import_id, created_at,
                                 created_by_membership_id, operator_person_id)
SELECT sqlc.arg('tenant_id'), k.kind, k.source_key, k.record_id, k.import_id, k.created_at, k.membership_id, k.operator_person_id
FROM   (SELECT unnest(sqlc.arg(kinds)::text[]) AS kind,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key,
               unnest(sqlc.arg(record_ids)::uuid[]) AS record_id,
               unnest(sqlc.arg(import_ids)::uuid[]) AS import_id,
               unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at,
               unnest(sqlc.arg(membership_ids)::uuid[]) AS membership_id,
               unnest(sqlc.arg(operator_person_ids)::uuid[]) AS operator_person_id) AS k
ON CONFLICT (tenant_id, kind, source_key) DO NOTHING;

-- name: GetSourceKeys :many
-- The claimed keys of one kind among a chunk's (primary key lookups).
SELECT tenant_id, kind, source_key, record_id, import_id, created_at, created_by_membership_id, operator_person_id
FROM   imports.source_keys
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    kind = sqlc.arg('kind')
AND    source_key = ANY(sqlc.arg('source_keys')::text[]);
