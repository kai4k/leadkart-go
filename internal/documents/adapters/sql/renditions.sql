-- documents module — the archive of rendered documents (ADR 0091). A row is inserted once and never
-- changed: the first rendition of a key wins. Tenant scoping is enforced by RLS; every WHERE keys on
-- tenant_id anyway.

-- name: InsertRendition :execrows
INSERT INTO documents.renditions (
    tenant_id, id, kind, source_id, source_version, variant, params_key, number, template_version,
    object_key, sha256, size_bytes, page_count, trigger, rendered_at,
    created_by_membership_id, created_by_operator_person_id
) VALUES (
    sqlc.arg('tenant_id'), sqlc.arg('id'), sqlc.arg('kind'), sqlc.arg('source_id'), sqlc.arg('source_version'),
    sqlc.arg('variant'), sqlc.arg('params_key'), sqlc.arg('number'), sqlc.arg('template_version'),
    sqlc.arg('object_key'), sqlc.arg('sha256'), sqlc.arg('size_bytes'), sqlc.arg('page_count'), sqlc.arg('trigger'),
    sqlc.arg('rendered_at'), sqlc.narg('created_by_membership_id'), sqlc.narg('created_by_operator_person_id')
)
ON CONFLICT (tenant_id, kind, source_id, source_version, variant, params_key) DO NOTHING;

-- name: GetRenditionByKey :one
SELECT tenant_id, id, kind, source_id, source_version, variant, params_key, number, template_version,
       object_key, sha256, size_bytes, page_count, trigger, rendered_at,
       created_by_membership_id, created_by_operator_person_id
FROM   documents.renditions
WHERE  tenant_id      = sqlc.arg('tenant_id')
AND    kind           = sqlc.arg('kind')
AND    source_id      = sqlc.arg('source_id')
AND    source_version = sqlc.arg('source_version')
AND    variant        = sqlc.arg('variant')
AND    params_key     = sqlc.arg('params_key');

-- name: GetRenditionByID :one
SELECT tenant_id, id, kind, source_id, source_version, variant, params_key, number, template_version,
       object_key, sha256, size_bytes, page_count, trigger, rendered_at,
       created_by_membership_id, created_by_operator_person_id
FROM   documents.renditions
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');
