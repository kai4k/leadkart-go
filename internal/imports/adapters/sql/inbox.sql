-- name: InsertInboxRows :exec
-- One chunk's held rows, one statement (ADR 0080: never COPY under RLS). An empty waiting-for kind is
-- no parent.
INSERT INTO imports.inbox_rows (id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons,
                                waiting_for_kind, waiting_for_key, status, created_by_membership_id, operator_person_id,
                                created_at, updated_at)
SELECT r.id, sqlc.arg('tenant_id'), r.import_id, r.import_id, r.kind, r.source_key, r.fingerprint, r.payload::jsonb, r.reasons::jsonb,
       NULLIF(r.waiting_for_kind, ''), NULLIF(r.waiting_for_key, ''), 'open', r.membership_id, r.operator_person_id,
       r.created_at, r.created_at
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(import_ids)::uuid[]) AS import_id,
               unnest(sqlc.arg(kinds)::text[]) AS kind,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key,
               unnest(sqlc.arg(fingerprints)::bytea[]) AS fingerprint,
               unnest(sqlc.arg(payloads)::text[]) AS payload,
               unnest(sqlc.arg(reasons)::text[]) AS reasons,
               unnest(sqlc.arg(waiting_for_kinds)::text[]) AS waiting_for_kind,
               unnest(sqlc.arg(waiting_for_keys)::text[]) AS waiting_for_key,
               unnest(sqlc.arg(membership_ids)::uuid[]) AS membership_id,
               unnest(sqlc.arg(operator_person_ids)::uuid[]) AS operator_person_id,
               unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at) AS r;

-- name: UpdateInboxRows :execrows
-- The changed rows, one statement; each row's version moves on by one. The caller has locked them.
UPDATE imports.inbox_rows AS r
SET    last_import_id = u.last_import_id, source_key = u.source_key, fingerprint = u.fingerprint,
       payload = u.payload::jsonb, reasons = u.reasons::jsonb,
       waiting_for_kind = NULLIF(u.waiting_for_kind, ''), waiting_for_key = NULLIF(u.waiting_for_key, ''),
       status = u.status, record_id = u.record_id, resolved_state = NULLIF(u.resolved_state, ''),
       dismiss_reason = NULLIF(u.dismiss_reason, ''), dismissed_by_membership_id = u.dismissed_by_membership_id,
       dismissed_by_operator_person_id = u.dismissed_by_operator_person_id, updated_at = u.updated_at,
       version = r.version + 1
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(last_import_ids)::uuid[]) AS last_import_id,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key,
               unnest(sqlc.arg(fingerprints)::bytea[]) AS fingerprint,
               unnest(sqlc.arg(payloads)::text[]) AS payload,
               unnest(sqlc.arg(reasons)::text[]) AS reasons,
               unnest(sqlc.arg(waiting_for_kinds)::text[]) AS waiting_for_kind,
               unnest(sqlc.arg(waiting_for_keys)::text[]) AS waiting_for_key,
               unnest(sqlc.arg(statuses)::text[]) AS status,
               unnest(sqlc.arg(record_ids)::uuid[]) AS record_id,
               unnest(sqlc.arg(resolved_states)::text[]) AS resolved_state,
               unnest(sqlc.arg(dismiss_reasons)::text[]) AS dismiss_reason,
               unnest(sqlc.arg(dismissed_by_membership_ids)::uuid[]) AS dismissed_by_membership_id,
               unnest(sqlc.arg(dismissed_by_operator_person_ids)::uuid[]) AS dismissed_by_operator_person_id,
               unnest(sqlc.arg(updated_ats)::timestamptz[]) AS updated_at) AS u
WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = u.id;

-- name: GetInboxRow :one
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetInboxRowForUpdate :one
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR UPDATE;

-- name: ListOpenInboxRowsByKeys :many
-- The open rows of one kind with any of the keys; served by idx_imports_inbox_rows_open_key.
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND kind = sqlc.arg('kind') AND status = 'open'
AND    source_key = ANY(sqlc.arg('source_keys')::text[])
ORDER  BY id;

-- name: LockOpenInboxRowsByKeys :many
-- ListOpenInboxRowsByKeys, row-locked in id order (two chunks never deadlock on one another).
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND kind = sqlc.arg('kind') AND status = 'open'
AND    source_key = ANY(sqlc.arg('source_keys')::text[])
ORDER  BY id
FOR UPDATE;

-- name: GetOpenInboxRowByFingerprint :one
-- A row's open twin (same kind, key and payload); served by idx_imports_inbox_rows_open_key.
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND kind = sqlc.arg('kind') AND status = 'open'
AND    source_key = sqlc.arg('source_key') AND fingerprint = sqlc.arg('fingerprint')
ORDER  BY created_at, id
LIMIT  1;

-- name: ListOpenInboxRowsWaitingOn :many
-- A parent's open children (one level deep); served by idx_imports_inbox_rows_open_waiting.
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND status = 'open'
AND    waiting_for_kind = sqlc.arg('waiting_for_kind') AND waiting_for_key = sqlc.arg('waiting_for_key')
ORDER  BY created_at, id;

-- name: ListInboxRowsPage :many
-- The inbox, newest first, keyset on (created_at, id) DESC (ADR 0038). Any of kinds (empty: every
-- kind), one import (first held or refreshed last; NULL: every import), one status (empty: every status).
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (cardinality(sqlc.arg('kinds')::text[]) = 0 OR kind = ANY(sqlc.arg('kinds')::text[]))
AND    (sqlc.narg('import_id')::uuid IS NULL OR import_id = sqlc.narg('import_id')::uuid OR last_import_id = sqlc.narg('import_id')::uuid)
AND    (sqlc.arg('status')::text = '' OR status = sqlc.arg('status')::text)
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');
