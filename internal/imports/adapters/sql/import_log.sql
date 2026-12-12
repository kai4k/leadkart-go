-- name: InsertImportChunk :execrows
-- The ledger row of one chunk; 0 rows when the chunk id is already recorded (a redelivery, or a
-- refusal retried under the same command id).
INSERT INTO imports.import_chunks (chunk_id, import_id, tenant_id, outcome, created, failed, recorded_at)
VALUES (sqlc.arg('chunk_id'), sqlc.arg('import_id'), sqlc.arg('tenant_id'), sqlc.arg('outcome'),
        sqlc.arg('created'), sqlc.arg('failed'), sqlc.arg('recorded_at'))
ON CONFLICT (chunk_id) DO NOTHING;

-- name: InsertImportLog :exec
INSERT INTO imports.import_log (id, tenant_id, kind, file_name, actor_membership_id, operator_person_id,
                                started_at, updated_at, created_count, failed_count, status)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('kind'), sqlc.arg('file_name'),
        sqlc.narg('actor_membership_id'), sqlc.narg('operator_person_id'),
        sqlc.arg('started_at'), sqlc.arg('updated_at'), sqlc.arg('created_count'), sqlc.arg('failed_count'), sqlc.arg('status'));

-- name: GetImportLogForUpdate :one
SELECT id, tenant_id, kind, file_name, actor_membership_id, operator_person_id, started_at, updated_at,
       created_count, failed_count, status
FROM   imports.import_log
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR UPDATE;

-- name: UpdateImportLog :exec
UPDATE imports.import_log
SET    started_at = sqlc.arg('started_at'), updated_at = sqlc.arg('updated_at'),
       created_count = sqlc.arg('created_count'), failed_count = sqlc.arg('failed_count'), status = sqlc.arg('status')
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetImportLog :one
SELECT id, tenant_id, kind, file_name, actor_membership_id, operator_person_id, started_at, updated_at,
       created_count, failed_count, status
FROM   imports.import_log
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListImportLogPage :many
-- One kind's imports, newest first, keyset on (started_at, id) DESC (ADR 0038); served by
-- idx_imports_import_log_tenant_kind_started.
SELECT id, tenant_id, kind, file_name, actor_membership_id, operator_person_id, started_at, updated_at,
       created_count, failed_count, status
FROM   imports.import_log
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    kind = sqlc.arg('kind')
AND    (started_at, id) < (sqlc.arg('cursor_started_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY started_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ExistsImportChunk :one
-- Whether the chunk is in the ledger (its apply to the inbox is then done; primary key lookup).
SELECT EXISTS (SELECT 1 FROM imports.import_chunks WHERE tenant_id = sqlc.arg('tenant_id') AND chunk_id = sqlc.arg('chunk_id'));
