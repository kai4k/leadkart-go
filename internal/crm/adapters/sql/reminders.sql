-- Reminder queries — crm.reminders is RLS+FORCE per slice A.2
-- migration 20260603000601. RLS bind happens at WithinTxPgxTenant —
-- queries here are tenant-blind.
--
-- Slice surfaces:
--   InsertReminder              → repo Add (subscriber / cron / HTTP)
--   GetReminderByID             → repo GetByID + UpdateByID load path
--   UpdateReminderState         → repo UpdateByID persist path
--                                   (rewrites the mutable cols)
--   ListPendingRemindersPage    → cursor-paginated pending list per ADR 0038
--   FindPendingMatureForLead    → mature-lead idempotency probe
--   ListConvertedLeadsForMatureScan → mature-lead daily scan input
--
-- mature-lead scan v0.2 approximation: the BRD says "no reorder in 3
-- months" but crmlead doesn't track reorders at slice 1; the v0.2
-- approximation uses converted_at < cutoff. v0.3 wires actual reorder
-- tracking.

-- name: InsertReminder :exec
INSERT INTO crm.reminders (
    id, tenant_id, lead_id, assigned_to_membership_id,
    created_by_membership_id, source_call_log_id,
    type, state,
    due_at, notes,
    sent_at, marked_sent_by_membership_id,
    cancelled_at, cancelled_by_membership_id, cancel_reason,
    created_at, responsible_membership_id
) VALUES (
    $1, $2, $3, $4,
    $5, $6,
    $7, $8,
    $9, $10,
    $11, $12,
    $13, $14, $15,
    $16, $17
);

-- name: GetReminderByID :one
SELECT id, tenant_id, lead_id, assigned_to_membership_id,
       created_by_membership_id, source_call_log_id,
       type, state,
       due_at, notes,
       sent_at, marked_sent_by_membership_id,
       cancelled_at, cancelled_by_membership_id, cancel_reason,
       created_at, responsible_membership_id
FROM   crm.reminders
WHERE  tenant_id = $1
  AND  id = $2;

-- name: GetReminderByIDForUpdate :one
-- The UpdateByID load path: the row is locked until the transaction ends, so a lead reassignment
-- that moves a reminder and its assignee marking it sent are serialised and the second sees the
-- first's committed state (no resurrected reminder). Tenant-explicit, not RLS alone.
SELECT id, tenant_id, lead_id, assigned_to_membership_id,
       created_by_membership_id, source_call_log_id,
       type, state,
       due_at, notes,
       sent_at, marked_sent_by_membership_id,
       cancelled_at, cancelled_by_membership_id, cancel_reason,
       created_at, responsible_membership_id
FROM   crm.reminders
WHERE  tenant_id = $1
  AND  id = $2
FOR UPDATE;

-- name: UpdateReminderState :exec
-- Rewrites the mutable columns: the lifecycle and the assignee (a pending
-- reminder follows its lead to the lead's new assignee, ADR 0076 W7).
-- tenant_id + lead_id + created_by + source_call_log_id + type + due_at +
-- notes + created_at are aggregate-immutable — this query
-- intentionally does NOT write them.
UPDATE crm.reminders
SET    state                       = $2,
       sent_at                     = $3,
       marked_sent_by_membership_id = $4,
       cancelled_at                = $5,
       cancelled_by_membership_id  = $6,
       cancel_reason               = $7,
       assigned_to_membership_id   = $8,
       responsible_membership_id   = $9
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  id = $1;

-- name: ListPendingReminderHolders :many
-- Cross-tenant, for the custody sweep (ADR 0076 L4) under TxScopePlatform: every distinct
-- (company, assignee, current stand-in) of the pending reminders.
SELECT DISTINCT tenant_id, assigned_to_membership_id, responsible_membership_id
FROM   crm.reminders
WHERE  state = 'pending';

-- name: SetPendingRemindersResponsible :execrows
-- The custody write: the stand-in of every pending reminder an assignee holds in one company. Never
-- the assignee, never a finished reminder. The stand-in is a projection that is refreshed again (by
-- the next sweep, or the next membership event), so a reminder another transaction is working on (an
-- assignment moving it, which locks in (due_at, id) order) is SKIPPED rather than waited for: the
-- sweep never blocks an assignment and can never deadlock with one (review G4 final M-7). The
-- locking subselect takes its rows in the same (due_at, id) order the assignment does.
UPDATE crm.reminders
SET    responsible_membership_id = sqlc.narg('responsible')::uuid
WHERE  id IN (
    SELECT r.id
    FROM   crm.reminders r
    WHERE  r.tenant_id = sqlc.arg('tenant_id')::uuid
      AND  r.assigned_to_membership_id = sqlc.arg('assignee')::uuid
      AND  r.state = 'pending'
    ORDER  BY r.due_at, r.id
    FOR UPDATE SKIP LOCKED
)
  AND  tenant_id = sqlc.arg('tenant_id')::uuid;

-- name: ListPendingRemindersPage :many
-- Cursor (keyset) pagination on (due_at ASC, id ASC) per ADR 0038. Hot
-- "today / upcoming / overdue" path uses the partial index
-- idx_crm_reminders_pending_assignee_due — overdue rows surface first
-- by virtue of the ASC ordering.
--
-- LIMIT is $page_size + 1 (peek-one-extra) — adapter strips the extra
-- row + sets HasMore based on the returned row count.
SELECT id, tenant_id, lead_id, assigned_to_membership_id,
       created_by_membership_id, source_call_log_id,
       type, state,
       due_at, notes,
       sent_at, marked_sent_by_membership_id,
       cancelled_at, cancelled_by_membership_id, cancel_reason,
       created_at, responsible_membership_id
FROM   crm.reminders rem
WHERE  rem.tenant_id = $1
  AND  rem.state = 'pending'
  AND  (sqlc.narg('assignee')::uuid IS NULL OR rem.assigned_to_membership_id = sqlc.narg('assignee')::uuid)
  -- the caller's lead scope (ADR 0076 V6): a reminder is visible exactly when its lead is
  AND  (sqlc.narg('lead_assignees')::uuid[] IS NULL OR rem.lead_id IN (
            SELECT l.id FROM crm.crm_leads l
            WHERE  l.tenant_id = $1
              AND  (l.assignee_membership_id = ANY(sqlc.narg('lead_assignees')::uuid[])
                    OR (sqlc.arg('lead_unassigned')::bool AND l.assignee_membership_id IS NULL))))
  AND  (sqlc.narg('type')::text IS NULL OR type = sqlc.narg('type')::text)
  AND  (sqlc.narg('lead_id')::uuid IS NULL OR lead_id = sqlc.narg('lead_id')::uuid)
  AND  (sqlc.narg('cursor_due_at')::timestamptz IS NULL OR
        (due_at, id) > (sqlc.narg('cursor_due_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY due_at ASC, id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListMyPendingRemindersPage :many
-- "My reminders" (the Home read, ADR 0076 L4): the pending reminders that remind $mine plus those whose
-- custody projection names $mine. A statement of its own so each arm is a plain equality that the
-- planner serves from its own partial index (idx_crm_reminders_pending_assignee_due,
-- idx_crm_reminders_pending_responsible_due) under a custom AND a generic plan; folded into the
-- catch-all list as "$n IS NULL OR ..." arms, a generic plan scanned the tenant's whole pending set.
-- Same (due_at ASC, id ASC) keyset and lead scope as ListPendingRemindersPage.
SELECT id, tenant_id, lead_id, assigned_to_membership_id,
       created_by_membership_id, source_call_log_id,
       type, state,
       due_at, notes,
       sent_at, marked_sent_by_membership_id,
       cancelled_at, cancelled_by_membership_id, cancel_reason,
       created_at, responsible_membership_id
FROM   crm.reminders rem
WHERE  rem.tenant_id = $1
  AND  rem.state = 'pending'
  AND  (rem.assigned_to_membership_id = sqlc.arg('mine')::uuid
        OR rem.responsible_membership_id = sqlc.arg('mine')::uuid)
  AND  (sqlc.narg('assignee')::uuid IS NULL OR rem.assigned_to_membership_id = sqlc.narg('assignee')::uuid)
  AND  (sqlc.narg('lead_assignees')::uuid[] IS NULL OR rem.lead_id IN (
            SELECT l.id FROM crm.crm_leads l
            WHERE  l.tenant_id = $1
              AND  (l.assignee_membership_id = ANY(sqlc.narg('lead_assignees')::uuid[])
                    OR (sqlc.arg('lead_unassigned')::bool AND l.assignee_membership_id IS NULL))))
  AND  (sqlc.narg('type')::text IS NULL OR type = sqlc.narg('type')::text)
  AND  (sqlc.narg('lead_id')::uuid IS NULL OR lead_id = sqlc.narg('lead_id')::uuid)
  AND  (sqlc.narg('cursor_due_at')::timestamptz IS NULL OR
        (due_at, id) > (sqlc.narg('cursor_due_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY due_at ASC, id ASC
LIMIT  sqlc.arg('page_size')::int;

-- name: ListClosedRemindersPageByLead :many
-- A lead's closed (sent or cancelled) reminders, newest closed first, keyset on (closed instant, id)
-- per ADR 0038. The closed instant is COALESCE(sent_at, cancelled_at) and the index
-- idx_crm_reminders_tenant_lead_closed is on exactly that expression, so the read repeats it verbatim.
-- LIMIT is page_size + 1 (peek one extra). The explicit tenant_id is the index condition; RLS alone
-- (an OR with is_platform()) never becomes one.
SELECT id, tenant_id, lead_id, assigned_to_membership_id,
       created_by_membership_id, source_call_log_id,
       type, state,
       due_at, notes,
       sent_at, marked_sent_by_membership_id,
       cancelled_at, cancelled_by_membership_id, cancel_reason,
       created_at, responsible_membership_id
FROM   crm.reminders
WHERE  tenant_id = $1
  AND  lead_id = $2
  AND  state <> 'pending'
  AND  (sqlc.narg('cursor_closed_at')::timestamptz IS NULL OR
        (COALESCE(sent_at, cancelled_at), id) < (sqlc.narg('cursor_closed_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER  BY COALESCE(sent_at, cancelled_at) DESC, id DESC
LIMIT  sqlc.arg('page_size')::int;

-- name: FindPendingMatureForLead :one
-- Hot-path probe for the mature-lead scheduler — saves the round-trip
-- of catching a SQLSTATE 23505 on the partial unique index. Returns at
-- most one row (the index enforces it).
SELECT id, tenant_id, lead_id, assigned_to_membership_id,
       created_by_membership_id, source_call_log_id,
       type, state,
       due_at, notes,
       sent_at, marked_sent_by_membership_id,
       cancelled_at, cancelled_by_membership_id, cancel_reason,
       created_at, responsible_membership_id
FROM   crm.reminders
WHERE  tenant_id = $1
  AND  lead_id   = $2
  AND  type      = 'mature_lead'
  AND  state     = 'pending';

-- name: ListConvertedLeadsForMatureScanAllTenants :many
-- Cross-tenant variant for the daily scan running under TxScopePlatform.
-- Returns (tenant_id, lead_id, assignee, contact_name, converted_at)
-- for every converted lead older than the cutoff. The river worker
-- runs once per day for the whole installation; using a single
-- platform-scoped query avoids a per-tenant tx round-trip when most
-- tenants have no qualifying leads.
SELECT id, tenant_id, assignee_membership_id, contact_name, converted_at
FROM   crm.crm_leads
WHERE  stage       = 'converted'
  AND  converted_at IS NOT NULL
  AND  converted_at < $1
  AND  assignee_membership_id IS NOT NULL
ORDER  BY tenant_id, converted_at ASC, id ASC
LIMIT  $2;
