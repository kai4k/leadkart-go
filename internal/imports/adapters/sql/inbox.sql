-- name: InsertInboxRows :many
-- One chunk's new rows, one statement (ADR 0080: never COPY under RLS): open rows (a hold), or rows
-- resolved as already there (a hold whose key was claimed). A row whose open twin (same company, kind,
-- key and fingerprint: uq_imports_inbox_rows_open_twin) exists is not written: a concurrent hold of the
-- same row waits on the index and then leaves the twin as it is. Rows are written in array order, which
-- the caller sorts by the index's columns (kind, source_key, fingerprint): two inserts of the same rows
-- then lock them in one order and never deadlock. A row whose id is there already (the same chunk
-- applied again) is not written either. Answers the id of every row written. An empty
-- waiting-for kind is no parent; an empty resolved state is none (open).
INSERT INTO imports.inbox_rows (id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons,
                                waiting_for_kind, waiting_for_key, status, record_id, resolved_state,
                                created_by_membership_id, operator_person_id, created_at, updated_at)
SELECT r.id, sqlc.arg('tenant_id'), r.import_id, r.import_id, r.kind, r.source_key, r.fingerprint, r.payload::jsonb, r.reasons::jsonb,
       NULLIF(r.waiting_for_kind, ''), NULLIF(r.waiting_for_key, ''), r.status, r.record_id, NULLIF(r.resolved_state, ''),
       r.membership_id, r.operator_person_id, r.created_at, r.created_at
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(import_ids)::uuid[]) AS import_id,
               unnest(sqlc.arg(kinds)::text[]) AS kind,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key,
               unnest(sqlc.arg(fingerprints)::bytea[]) AS fingerprint,
               unnest(sqlc.arg(payloads)::text[]) AS payload,
               unnest(sqlc.arg(reasons)::text[]) AS reasons,
               unnest(sqlc.arg(waiting_for_kinds)::text[]) AS waiting_for_kind,
               unnest(sqlc.arg(waiting_for_keys)::text[]) AS waiting_for_key,
               unnest(sqlc.arg(statuses)::text[]) AS status,
               unnest(sqlc.arg(record_ids)::uuid[]) AS record_id,
               unnest(sqlc.arg(resolved_states)::text[]) AS resolved_state,
               unnest(sqlc.arg(membership_ids)::uuid[]) AS membership_id,
               unnest(sqlc.arg(operator_person_ids)::uuid[]) AS operator_person_id,
               unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at) AS r
ON CONFLICT DO NOTHING -- no target: the open-twin index AND the id (a chunk applied twice, ADR 0067)
RETURNING id;

-- name: ListOpenInboxTwins :many
-- The open rows that are twins of any of the given (kind, key, fingerprint) triples: the refresh's
-- targets. Served by uq_imports_inbox_rows_open_twin (one probe per triple).
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version,
       edited_by_membership_id, edited_by_operator_person_id, edited_at
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND status = 'open'
AND    (kind, source_key, fingerprint) IN (SELECT unnest(sqlc.arg(kinds)::text[]),
                                                  unnest(sqlc.arg(source_keys)::text[]),
                                                  unnest(sqlc.arg(fingerprints)::bytea[]))
ORDER  BY id;

-- name: UpdateInboxRows :execrows
-- The changed rows, one statement; each row's version moves on by one. The caller has locked them.
UPDATE imports.inbox_rows AS r
SET    last_import_id = u.last_import_id, source_key = u.source_key, fingerprint = u.fingerprint,
       payload = u.payload::jsonb, reasons = u.reasons::jsonb,
       waiting_for_kind = NULLIF(u.waiting_for_kind, ''), waiting_for_key = NULLIF(u.waiting_for_key, ''),
       status = u.status, record_id = u.record_id, resolved_state = NULLIF(u.resolved_state, ''),
       dismiss_reason = NULLIF(u.dismiss_reason, ''), dismissed_by_membership_id = u.dismissed_by_membership_id,
       dismissed_by_operator_person_id = u.dismissed_by_operator_person_id,
       edited_by_membership_id = u.edited_by_membership_id, edited_by_operator_person_id = u.edited_by_operator_person_id,
       edited_at = u.edited_at, updated_at = u.updated_at, version = r.version + 1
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
               unnest(sqlc.arg(edited_by_membership_ids)::uuid[]) AS edited_by_membership_id,
               unnest(sqlc.arg(edited_by_operator_person_ids)::uuid[]) AS edited_by_operator_person_id,
               unnest(sqlc.arg(edited_ats)::timestamptz[]) AS edited_at,
               unnest(sqlc.arg(updated_ats)::timestamptz[]) AS updated_at) AS u
WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = u.id;

-- name: GetInboxRow :one
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version,
       edited_by_membership_id, edited_by_operator_person_id, edited_at
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetInboxRowForUpdate :one
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version,
       edited_by_membership_id, edited_by_operator_person_id, edited_at
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR UPDATE;

-- name: ListOpenInboxRowsByKeys :many
-- The open rows of one kind with any of the keys; served by uq_imports_inbox_rows_open_twin (its (tenant_id, kind, source_key) prefix).
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version,
       edited_by_membership_id, edited_by_operator_person_id, edited_at
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND kind = sqlc.arg('kind') AND status = 'open'
AND    source_key = ANY(sqlc.arg('source_keys')::text[])
ORDER  BY id;

-- name: LockOpenInboxRowsByKeys :many
-- ListOpenInboxRowsByKeys, row-locked in id order (two chunks never deadlock on one another).
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version,
       edited_by_membership_id, edited_by_operator_person_id, edited_at
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND kind = sqlc.arg('kind') AND status = 'open'
AND    source_key = ANY(sqlc.arg('source_keys')::text[])
ORDER  BY id
FOR UPDATE;

-- name: ListOpenInboxRowsWaitingOn :many
-- The open children (one level deep) of the parents of one kind with any of the keys (at most one
-- chunk's worth), oldest first; served by idx_imports_inbox_rows_open_waiting.
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version,
       edited_by_membership_id, edited_by_operator_person_id, edited_at
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND status = 'open'
AND    waiting_for_kind = sqlc.arg('waiting_for_kind')::text AND waiting_for_key = ANY(sqlc.arg('waiting_for_keys')::text[])
ORDER  BY created_at, id;

-- name: LockInboxRowsByIDs :many
-- The rows with any of the ids (at most one chunk's worth), row-locked in id order (two writers never
-- deadlock on one another). Each row is named by its key alone and locked there (a sub-SELECT FOR UPDATE
-- per id, taken in id order: the ids are sorted before the probes, and a nested loop keeps its outer order),
-- the company checked outside it, as a row named by its key is: written as `tenant_id = $1 AND id = ANY($2)`,
-- a generic plan priced the company at 1 / n_distinct(tenant_id) beside a long tail of small companies and
-- walked the company's rows through idx_imports_inbox_rows_tenant_created with the ids as a filter, under
-- the lock (lane ST). The ids are taken once each, as `id = ANY` took them.
-- Row security keeps the lock in the company: the probe locks by id alone, and the caller runs in its company's
-- tenant transaction, whose RLS hides another company's row from the probe, so a foreign id is never locked
-- (a platform session, which RLS lets through, would lock it until commit and drop it; none calls this).
SELECT r.id, r.tenant_id, r.import_id, r.last_import_id, r.kind, r.source_key, r.fingerprint, r.payload, r.reasons, r.waiting_for_kind,
       r.waiting_for_key, r.status, r.record_id, r.resolved_state, r.dismiss_reason, r.dismissed_by_membership_id,
       r.dismissed_by_operator_person_id, r.created_by_membership_id, r.operator_person_id, r.created_at, r.updated_at, r.version,
       r.edited_by_membership_id, r.edited_by_operator_person_id, r.edited_at
FROM   (SELECT DISTINCT unnest(sqlc.arg('ids')::uuid[]) AS id ORDER BY id) x
CROSS  JOIN LATERAL (
         SELECT ir.id, ir.tenant_id, ir.import_id, ir.last_import_id, ir.kind, ir.source_key, ir.fingerprint, ir.payload, ir.reasons, ir.waiting_for_kind,
                ir.waiting_for_key, ir.status, ir.record_id, ir.resolved_state, ir.dismiss_reason, ir.dismissed_by_membership_id,
                ir.dismissed_by_operator_person_id, ir.created_by_membership_id, ir.operator_person_id, ir.created_at, ir.updated_at, ir.version,
                ir.edited_by_membership_id, ir.edited_by_operator_person_id, ir.edited_at
         FROM   imports.inbox_rows ir
         WHERE  ir.id = x.id
         FOR    UPDATE) r
WHERE  r.tenant_id = sqlc.arg('tenant_id')::uuid
ORDER  BY x.id;

-- name: GetOpenInboxTwin :one
-- The open row of one kind, key and payload (fingerprint): the row an edit would repeat; served by
-- uq_imports_inbox_rows_open_twin.
SELECT id
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id') AND kind = sqlc.arg('kind') AND source_key = sqlc.arg('source_key')
AND    fingerprint = sqlc.arg('fingerprint') AND status = 'open';

-- name: ListInboxRowsWaitingOn :many
-- A parent's children of kinds in every status (one level deep), oldest first, at most row_limit: the
-- rows a row's read names as waiting for it (final review M5: capped); served by
-- idx_imports_inbox_rows_tenant_waiting (every status, unlike the open-only index).
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version,
       edited_by_membership_id, edited_by_operator_person_id, edited_at
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    waiting_for_kind = sqlc.arg('waiting_for_kind') AND waiting_for_key = sqlc.arg('waiting_for_key')
AND    kind = ANY(sqlc.arg('kinds')::text[])
ORDER  BY created_at, id
LIMIT  sqlc.arg('row_limit');

-- name: CountInboxRowsWaitingOn :one
-- How many children of kinds, in every status, a parent has (the read's waiting_children_total); the
-- same index as ListInboxRowsWaitingOn.
SELECT count(*)::bigint
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    waiting_for_kind = sqlc.arg('waiting_for_kind') AND waiting_for_key = sqlc.arg('waiting_for_key')
AND    kind = ANY(sqlc.arg('kinds')::text[]);

-- name: ListInboxRowsPage :many
-- The inbox, newest first, keyset on (created_at, id) DESC (ADR 0038). Any of kinds (empty: every
-- kind), one import (first held or refreshed last; NULL: every import), one status (empty: every status).
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version,
       edited_by_membership_id, edited_by_operator_person_id, edited_at
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (cardinality(sqlc.arg('kinds')::text[]) = 0 OR kind = ANY(sqlc.arg('kinds')::text[]))
AND    (sqlc.narg('import_id')::uuid IS NULL OR import_id = sqlc.narg('import_id')::uuid OR last_import_id = sqlc.narg('import_id')::uuid)
AND    (sqlc.arg('status')::text = '' OR status = sqlc.arg('status')::text)
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListOpenInboxRowsPage :many
-- The open inbox (the default view), newest first, keyset on (created_at, id) DESC (ADR 0038); kinds and
-- import as ListInboxRowsPage. The literal status lets every plan, the generic one included, use
-- idx_imports_inbox_rows_open_created and skip the resolved rows, never deleted (final review M3).
SELECT id, tenant_id, import_id, last_import_id, kind, source_key, fingerprint, payload, reasons, waiting_for_kind,
       waiting_for_key, status, record_id, resolved_state, dismiss_reason, dismissed_by_membership_id,
       dismissed_by_operator_person_id, created_by_membership_id, operator_person_id, created_at, updated_at, version,
       edited_by_membership_id, edited_by_operator_person_id, edited_at
FROM   imports.inbox_rows
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status = 'open'
AND    (cardinality(sqlc.arg('kinds')::text[]) = 0 OR kind = ANY(sqlc.arg('kinds')::text[]))
AND    (sqlc.narg('import_id')::uuid IS NULL OR import_id = sqlc.narg('import_id')::uuid OR last_import_id = sqlc.narg('import_id')::uuid)
AND    (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');
