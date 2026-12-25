-- CallLog queries — crm.call_logs is RLS+FORCE per ADR 0006 +
-- migration 20260602000001. Append-only: no UPDATE / DELETE queries.
--
-- Slice A.2 (migration 20260603000602) added callback_window_start_at
-- + callback_window_end_at columns per BRD §4.5. The CallLogged
-- integration event carries them so the Reminder slice's subscriber
-- can mint a callback reminder when the caller stamped a window.

-- name: InsertCallLog :exec
INSERT INTO crm.call_logs (
    id, tenant_id, lead_id, outcome, notes,
    logged_by_membership_id, logged_at, created_at,
    callback_window_start_at, callback_window_end_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: GetCallLogByID :one
SELECT id, tenant_id, lead_id, outcome, notes,
       logged_by_membership_id, logged_at, created_at,
       callback_window_start_at, callback_window_end_at,
       import_id, source_key, by_name
FROM   crm.call_logs
WHERE  id = $1;

-- name: ListCallLogsPageByLead :many
-- One keyset page of a lead's call log, newest first on (logged_at, id) per ADR 0038 (LIMIT is
-- page_size + 1: peek one extra). The explicit tenant_id is what lets the (tenant_id, lead_id, ...) index
-- serve the read: the RLS policy is an OR with is_platform(), which never becomes an index condition.
-- The lead and the leads merged into it (at most 19) each give one index-ordered page; the outer sort
-- therefore sees at most 20 pages, however long the histories are.
SELECT c.id, c.tenant_id, c.lead_id, c.outcome, c.notes, c.logged_by_membership_id, c.logged_at, c.created_at, c.callback_window_start_at, c.callback_window_end_at, c.import_id, c.source_key, c.by_name
FROM   unnest(ARRAY(SELECT m.id FROM crm.crm_leads m WHERE m.tenant_id = $1 AND m.merged_into_id = sqlc.arg('lead_id')::uuid LIMIT 19) || sqlc.arg('lead_id')::uuid) AS ids(id)
CROSS  JOIN LATERAL (
    SELECT id, tenant_id, lead_id, outcome, notes, logged_by_membership_id, logged_at, created_at, callback_window_start_at, callback_window_end_at, import_id, source_key, by_name
    FROM   crm.call_logs t
    WHERE  t.tenant_id = $1
      AND  t.lead_id = ids.id
      AND  (sqlc.narg('cursor_logged_at')::timestamptz IS NULL OR
            (t.logged_at, t.id) < (sqlc.narg('cursor_logged_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
    ORDER  BY t.logged_at DESC, t.id DESC
    LIMIT  sqlc.arg('page_size')::int
) c
ORDER  BY c.logged_at DESC, c.id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: InsertImportedCallLogs :exec
-- The calls of one lead follow-ups import chunk (calllog.NewImported), all of ONE tenant and ONE import, in one
-- multi-row statement (INSERT ... SELECT FROM unnest, never COPY: the table has FORCE RLS). A missing by_name
-- travels as ''. uq_call_logs_source_key refuses a key the company already holds.
INSERT INTO crm.call_logs (
    id, tenant_id, lead_id, outcome, notes, logged_by_membership_id, logged_at, created_at,
    import_id, source_key, by_name
)
SELECT u.id, sqlc.arg(tenant_id)::uuid, u.lead_id, u.outcome, u.notes, u.logged_by_membership_id, u.logged_at, u.created_at,
       sqlc.arg(import_id)::uuid, u.source_key, NULLIF(u.by_name, '')
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(lead_ids)::uuid[]) AS lead_id,
               unnest(sqlc.arg(outcomes)::text[]) AS outcome,
               unnest(sqlc.arg(notes)::text[]) AS notes,
               unnest(sqlc.arg(logged_by_membership_ids)::uuid[]) AS logged_by_membership_id,
               unnest(sqlc.arg(logged_ats)::timestamptz[]) AS logged_at,
               unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key,
               unnest(sqlc.arg(by_names)::text[]) AS by_name) AS u;

-- name: ListCallLogIDsBySourceKeys :many
-- The keys among `keys` some call of the company carries as the key an import landed it under, each with its
-- call id and the import that landed it. Served by uq_call_logs_source_key.
SELECT source_key::text AS source_key, id, import_id
FROM   crm.call_logs
WHERE  tenant_id = $1
  AND  source_key = ANY(sqlc.arg('keys')::text[]);
