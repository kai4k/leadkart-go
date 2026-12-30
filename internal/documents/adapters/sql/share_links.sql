-- documents module — expiring public links to documents (ADR 0091). A link is inserted once,
-- updated once to revoke it and never deleted. Tenant scoping is enforced by RLS.

-- name: InsertShareLink :exec
INSERT INTO documents.share_links (
    tenant_id, id, kind, source_id, params_from, params_to, token_sha256, expires_at, created_at,
    created_by_membership_id, created_by_operator_person_id
) VALUES (
    sqlc.arg('tenant_id'), sqlc.arg('id'), sqlc.arg('kind'), sqlc.arg('source_id'), sqlc.arg('params_from'), sqlc.arg('params_to'),
    sqlc.arg('token_sha256'), sqlc.arg('expires_at'), sqlc.arg('created_at'),
    sqlc.narg('created_by_membership_id'), sqlc.narg('created_by_operator_person_id')
);

-- name: GetShareLinkByID :one
SELECT tenant_id, id, kind, source_id, token_sha256, expires_at, created_at,
       created_by_membership_id, created_by_operator_person_id,
       revoked_at, revoke_reason, revoked_by_membership_id, revoked_by_operator_person_id,
       params_from, params_to
FROM   documents.share_links
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: GetShareLinkByIDForUpdate :one
SELECT tenant_id, id, kind, source_id, token_sha256, expires_at, created_at,
       created_by_membership_id, created_by_operator_person_id,
       revoked_at, revoke_reason, revoked_by_membership_id, revoked_by_operator_person_id,
       params_from, params_to
FROM   documents.share_links
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
FOR UPDATE;

-- The public read asks before the company is known: one row by the unique token hash.
-- name: GetShareLinkByTokenHash :one
SELECT tenant_id, id, kind, source_id, token_sha256, expires_at, created_at,
       created_by_membership_id, created_by_operator_person_id,
       revoked_at, revoke_reason, revoked_by_membership_id, revoked_by_operator_person_id,
       params_from, params_to
FROM   documents.share_links
WHERE  token_sha256 = sqlc.arg('token_sha256');

-- name: ListShareLinksBySource :many
SELECT tenant_id, id, kind, source_id, token_sha256, expires_at, created_at,
       created_by_membership_id, created_by_operator_person_id,
       revoked_at, revoke_reason, revoked_by_membership_id, revoked_by_operator_person_id,
       params_from, params_to
FROM   documents.share_links
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    kind      = sqlc.arg('kind')
AND    source_id = sqlc.arg('source_id')
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('page_limit');

-- name: RevokeShareLink :execrows
UPDATE documents.share_links
SET    revoked_at                    = sqlc.arg('revoked_at'),
       revoke_reason                 = sqlc.arg('revoke_reason'),
       revoked_by_membership_id      = sqlc.narg('revoked_by_membership_id'),
       revoked_by_operator_person_id = sqlc.narg('revoked_by_operator_person_id')
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
AND    revoked_at IS NULL;
