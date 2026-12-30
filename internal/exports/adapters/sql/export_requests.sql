-- exports module — export requests (ADR 0094). Tenant scoping is enforced by RLS; every WHERE keys
-- on tenant_id anyway.

-- name: LockMember :exec
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg('membership_id')::text, 0));

-- name: ListPendingByMember :many
SELECT tenant_id, id, membership_id, route, name, format, query, claims, status, row_count, file_name,
       object_key, created_at, ready_at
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
       object_key, created_at, ready_at
FROM   exports.requests
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: GetRequestForUpdate :one
SELECT tenant_id, id, membership_id, route, name, format, query, claims, status, row_count, file_name,
       object_key, created_at, ready_at
FROM   exports.requests
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
FOR UPDATE;

-- name: FinishRequest :exec
UPDATE exports.requests
SET    status     = sqlc.arg('status'),
       row_count  = sqlc.arg('row_count'),
       file_name  = sqlc.arg('file_name'),
       object_key = sqlc.arg('object_key'),
       ready_at   = sqlc.narg('ready_at')
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    id         = sqlc.arg('id');

-- name: ListTenantsWithRequestsBefore :many
SELECT DISTINCT tenant_id
FROM   exports.requests
WHERE  created_at < sqlc.arg('before');

-- name: DeleteRequestsBefore :exec
DELETE FROM exports.requests
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    created_at < sqlc.arg('before');

-- name: DeleteExportFilesDue :exec
-- The files that have outlived their download time, and those of the requests about to be purged,
-- by the key the build job writes.
DELETE FROM common.stored_files f
USING  exports.requests r
WHERE  r.tenant_id  = sqlc.arg('tenant_id')
AND    (r.ready_at < sqlc.arg('files_before') OR r.created_at < sqlc.arg('rows_before'))
AND    f.tenant_id  = r.tenant_id
AND    f.object_key = 't/' || r.tenant_id::text || '/exports/' || r.id::text;
