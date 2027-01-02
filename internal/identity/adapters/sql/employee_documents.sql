-- name: LockEmployeeDocuments :exec
-- Serialises the adds of one member, so the limit holds under concurrent requests.
SELECT pg_advisory_xact_lock(hashtextextended('identity.employee_documents:' || sqlc.arg(membership_id)::uuid::text, 0));

-- name: InsertEmployeeDocument :exec
INSERT INTO identity.employee_documents (
    tenant_id, id, membership_id, kind, title, file_id, content_type, size_bytes,
    uploaded_by_membership_id, uploaded_by_operator_person_id, uploaded_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: GetEmployeeDocument :one
SELECT tenant_id, id, membership_id, kind, title, file_id, content_type, size_bytes, uploaded_by_membership_id, uploaded_by_operator_person_id, uploaded_at, archived_by_membership_id, archived_by_operator_person_id, archived_at, archive_reason
FROM identity.employee_documents WHERE tenant_id = $1 AND id = $2;

-- name: GetEmployeeDocumentForUpdate :one
SELECT tenant_id, id, membership_id, kind, title, file_id, content_type, size_bytes, uploaded_by_membership_id, uploaded_by_operator_person_id, uploaded_at, archived_by_membership_id, archived_by_operator_person_id, archived_at, archive_reason
FROM identity.employee_documents WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ArchiveEmployeeDocument :exec
UPDATE identity.employee_documents
SET archived_by_membership_id = $3, archived_by_operator_person_id = $4, archived_at = $5, archive_reason = $6
WHERE tenant_id = $1 AND id = $2;

-- name: ListEmployeeDocuments :many
SELECT tenant_id, id, membership_id, kind, title, file_id, content_type, size_bytes, uploaded_by_membership_id, uploaded_by_operator_person_id, uploaded_at, archived_by_membership_id, archived_by_operator_person_id, archived_at, archive_reason
FROM identity.employee_documents
WHERE tenant_id = $1 AND membership_id = $2 AND (archived_at IS NOT NULL) = sqlc.arg(archived)::boolean
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR uploaded_at < sqlc.narg(before_at)
       OR (uploaded_at = sqlc.narg(before_at) AND id > sqlc.narg(after_id)::uuid))
ORDER BY uploaded_at DESC, id
LIMIT sqlc.arg(row_limit);

-- name: CountActiveEmployeeDocuments :one
SELECT count(*) FROM identity.employee_documents
WHERE tenant_id = $1 AND membership_id = $2 AND archived_at IS NULL;
