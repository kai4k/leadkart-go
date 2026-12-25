-- exports module — export requests (ADR 0094). Tenant scoping is enforced by RLS; every WHERE keys
-- on tenant_id anyway.

-- name: LockMember :exec
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg('membership_id')::text, 0));

-- name: ListPendingByMember :many
SELECT tenant_id, id, membership_id, route, name, format, query, claims, status, row_count, file_name,
       created_at, ready_at
FROM   exports.requests
WHERE  tenant_id     = sqlc.arg('tenant_id')
AND    membership_id = sqlc.arg('membership_id')
AND    status        = 'pending';

-- name: InsertRequest :exec
INSERT INTO exports.requests (
    tenant_id, id, membership_id, route, name, format, query, claims, status, created_at
) VALUES (
    sqlc.arg('tenant_id'), sqlc.arg('id'), sqlc.arg('membership_id'), sqlc.arg('route'), sqlc.arg('name'),
    sqlc.arg('format'), sqlc.arg('query'), sqlc.arg('claims'), sqlc.arg('status'), sqlc.arg('created_at')
);

-- name: GetRequest :one
SELECT tenant_id, id, membership_id, route, name, format, query, claims, status, row_count, file_name,
       created_at, ready_at
FROM   exports.requests
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: GetRequestForUpdate :one
SELECT tenant_id, id, membership_id, route, name, format, query, claims, status, row_count, file_name,
       created_at, ready_at
FROM   exports.requests
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
FOR UPDATE;

-- name: FinishRequest :exec
UPDATE exports.requests
SET    status     = sqlc.arg('status'),
       row_count  = sqlc.arg('row_count'),
       file_name  = sqlc.arg('file_name'),
       ready_at   = sqlc.narg('ready_at')
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    id         = sqlc.arg('id');

-- name: ListTenantsWithRequestsBefore :many
SELECT DISTINCT tenant_id
FROM   exports.requests
WHERE  created_at < sqlc.arg('before');

-- name: SetRequestFile :exec
UPDATE exports.requests
SET    content   = sqlc.arg('content')
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: GetRequestFile :one
SELECT content
FROM   exports.requests
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: ClearFilesReadyBefore :exec
UPDATE exports.requests
SET    content   = NULL
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    ready_at  < sqlc.arg('ready_before')
AND    content IS NOT NULL;

-- name: DeleteRequestsBefore :exec
DELETE FROM exports.requests
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    created_at < sqlc.arg('before');
