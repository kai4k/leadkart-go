-- Lead note queries: crm.lead_notes is RLS+FORCE and append-only (migrations 20261225010001, 20261225010002).
-- No UPDATE or DELETE statement exists, and the application role holds none of those privileges.

-- name: InsertLeadNote :execrows
-- A note carrying an import and a source key that is already stored is not stored again (the same
-- workbook row replayed is the same note): zero rows tells the caller to raise no event.
INSERT INTO crm.lead_notes (
    id, tenant_id, lead_id, body, created_by_membership_id, by_name, import_id, source_key, created_at
) VALUES ($1, $2, $3, $4, $5, $6, sqlc.narg('import_id'), sqlc.narg('source_key'), $7)
ON CONFLICT (tenant_id, import_id, source_key) WHERE import_id IS NOT NULL DO NOTHING;

-- name: ListLeadNotesPageByLead :many
-- One keyset page of a lead's notes, newest first on (created_at, id) per ADR 0038 (LIMIT is page_size + 1:
-- peek one extra). The explicit tenant_id is what lets the (tenant_id, lead_id, ...) index serve the read:
-- the RLS policy is an OR with is_platform(), which never becomes an index condition.
SELECT id, tenant_id, lead_id, body, created_by_membership_id, by_name, import_id, source_key, created_at
FROM   crm.lead_notes
WHERE  tenant_id = $1
  AND  lead_id = $2
  AND  (sqlc.narg('cursor_created_at')::timestamptz IS NULL OR
        (created_at, id) < (sqlc.narg('cursor_created_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;
