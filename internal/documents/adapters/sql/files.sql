-- documents module — uploaded letterhead images (ADR 0091). A row is inserted once and never
-- changed. Tenant scoping is enforced by RLS; every WHERE keys on tenant_id anyway.

-- name: InsertFile :exec
INSERT INTO documents.files (
    tenant_id, id, purpose, content_type, size_bytes, width, height, sha256, object_key, original_name,
    created_by_membership_id, created_by_operator_person_id, created_at
) VALUES (
    sqlc.arg('tenant_id'), sqlc.arg('id'), sqlc.arg('purpose'), sqlc.arg('content_type'), sqlc.arg('size_bytes'),
    sqlc.arg('width'), sqlc.arg('height'), sqlc.arg('sha256'), sqlc.arg('object_key'), sqlc.arg('original_name'),
    sqlc.narg('created_by_membership_id'), sqlc.narg('created_by_operator_person_id'), sqlc.arg('created_at')
);

-- name: GetFile :one
SELECT tenant_id, id, purpose, content_type, size_bytes, width, height, sha256, object_key, original_name,
       created_by_membership_id, created_by_operator_person_id, created_at
FROM   documents.files
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');
