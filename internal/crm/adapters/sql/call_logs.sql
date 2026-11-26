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
       callback_window_start_at, callback_window_end_at
FROM   crm.call_logs
WHERE  id = $1;

-- name: ListCallLogsPageByLead :many
-- One keyset page of a lead's call log, newest first on (logged_at, id) per ADR 0038 (LIMIT is
-- page_size + 1: peek one extra). The explicit tenant_id is what lets the (tenant_id, lead_id, ...) index
-- serve the read: the RLS policy is an OR with is_platform(), which never becomes an index condition.
SELECT id, tenant_id, lead_id, outcome, notes,
       logged_by_membership_id, logged_at, created_at,
       callback_window_start_at, callback_window_end_at
FROM   crm.call_logs
WHERE  tenant_id = $1
  AND  lead_id = $2
  AND  (sqlc.narg('cursor_logged_at')::timestamptz IS NULL OR
        (logged_at, id) < (sqlc.narg('cursor_logged_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY logged_at DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListCallLogsByLead :many
SELECT id, tenant_id, lead_id, outcome, notes,
       logged_by_membership_id, logged_at, created_at,
       callback_window_start_at, callback_window_end_at
FROM   crm.call_logs
WHERE  lead_id = $1
ORDER  BY logged_at DESC, id DESC;
