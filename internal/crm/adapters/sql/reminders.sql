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

-- name: InsertReminder :exec
INSERT INTO crm.reminders (
    id, tenant_id, lead_id, assigned_to_membership_id,
    created_by_membership_id, source_call_log_id,
    type, state,
    due_at, notes,
    sent_at, marked_sent_by_membership_id,
    cancelled_at, cancelled_by_membership_id, cancel_reason,
    created_at, responsible_membership_id, due_notified_at, lead_owner_membership_id
) VALUES (
    $1, $2, $3, $4,
    $5, $6,
    $7, $8,
    $9, $10,
    $11, $12,
    $13, $14, $15,
    $16, $17, $18, $19
);

-- name: GetReminderByID :one
SELECT id, tenant_id, lead_id, assigned_to_membership_id,
       created_by_membership_id, source_call_log_id,
       type, state,
       due_at, notes,
       sent_at, marked_sent_by_membership_id,
       cancelled_at, cancelled_by_membership_id, cancel_reason,
       created_at, responsible_membership_id, due_notified_at, lead_owner_membership_id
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
       created_at, responsible_membership_id, due_notified_at, lead_owner_membership_id
FROM   crm.reminders
WHERE  tenant_id = $1
  AND  id = $2
FOR UPDATE;

-- name: UpdateReminderState :exec
-- Rewrites the mutable columns: the lifecycle, the assignee (a pending
-- reminder follows its lead to the lead's new assignee, ADR 0076 W7), and what a
-- reschedule changes: the due time, the note and the due notice.
-- A merge of two leads also moves lead_id, and with it lead_owner_membership_id becomes the new lead's owner (no
-- assignment event would ever say so). tenant_id + created_by + source_call_log_id + type + created_at
-- are aggregate-immutable — this query
-- intentionally does NOT write them.
UPDATE crm.reminders AS r
SET    state                       = $2,
       sent_at                     = $3,
       marked_sent_by_membership_id = $4,
       cancelled_at                = $5,
       cancelled_by_membership_id  = $6,
       cancel_reason               = $7,
       assigned_to_membership_id   = $8,
       responsible_membership_id   = $9,
       lead_id                     = sqlc.arg('lead_id')::uuid,
       lead_owner_membership_id    = CASE WHEN r.lead_id = sqlc.arg('lead_id')::uuid THEN r.lead_owner_membership_id
                                          ELSE (SELECT l.assignee_membership_id FROM crm.crm_leads l
                                                WHERE l.tenant_id = sqlc.arg('tenant_id') AND l.id = sqlc.arg('lead_id')::uuid)
                                     END,
       due_at                      = $10,
       notes                       = $11,
       due_notified_at             = $12
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  r.id = $1;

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
       created_at, responsible_membership_id, due_notified_at, lead_owner_membership_id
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
       created_at, responsible_membership_id, due_notified_at, lead_owner_membership_id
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
       created_at, responsible_membership_id, due_notified_at, lead_owner_membership_id
FROM   crm.reminders
WHERE  tenant_id = $1
  AND  lead_id   = $2
  AND  type      = 'mature_lead'
  AND  state     = 'pending';

-- name: ListConvertedLeadsForMatureScanAllTenants :many
-- Cross-tenant variant for the daily scan running under TxScopePlatform.
-- Returns (tenant_id, lead_id, assignee, contact_name, converted_at, mature_after_days, last_raised_at,
-- pending_reminder_id) for every converted lead older than its company's mature days, with or without an
-- assignee. The river worker runs once per day for the whole installation; using a single platform-scoped
-- query avoids a per-tenant tx round-trip when most tenants have no qualifying leads.
-- last_raised_at is when the latest reorder reminder last became due and pending_reminder_id the one still
-- open, so the worker, which asks Orders for the last order, reminds once per interval and repeats an
-- unsettled one. The caller pages by the last row it read (tenant, converted_at, id), so one run reaches
-- every candidate.
SELECT l.id, l.tenant_id, l.assignee_membership_id, l.contact_name, l.converted_at,
       COALESCE(s.mature_after_days, sqlc.arg(default_days)::int)::int AS mature_after_days,
       (SELECT max(r.due_at) FROM crm.reminders r
        WHERE r.tenant_id = l.tenant_id AND r.lead_id = l.id AND r.type = 'mature_lead')::timestamptz AS last_raised_at,
       COALESCE((SELECT p.id::text FROM crm.reminders p
                 WHERE p.tenant_id = l.tenant_id AND p.lead_id = l.id
                   AND p.type = 'mature_lead' AND p.state = 'pending'), '')::text AS pending_reminder_id
FROM   crm.crm_leads l
LEFT   JOIN crm.lead_settings s ON s.tenant_id = l.tenant_id
WHERE  l.stage       = 'converted'
  AND  l.converted_at IS NOT NULL
  AND  l.converted_at < sqlc.arg(now)::timestamptz - make_interval(days => COALESCE(s.mature_after_days, sqlc.arg(default_days)::int))
  AND  (l.tenant_id, l.converted_at, l.id) > (sqlc.arg('after_tenant')::uuid, sqlc.arg('after_converted_at')::timestamptz, sqlc.arg('after_lead')::uuid)
ORDER  BY l.tenant_id, l.converted_at ASC, l.id ASC
LIMIT  sqlc.arg('batch');

-- name: ListRemindersDueToNotifyAllTenants :many
-- The due scan's candidates, across companies under platform scope: pending reminders whose due notice is not yet
-- raised and whose due time is at or before the cutoff (now plus the notice lead), earliest first. Candidates only,
-- no lock: the once-only guarantee is Reminder.MarkDueNotified under UpdateByID's row lock. Served by
-- idx_crm_reminders_due_unnotified (due_at, id), in its order. A lost lead's reminder is never a candidate (its follow-ups
-- are cancelled when it is lost; this covers the moment between the two): an anti-join probing the lead by its key.
SELECT r.tenant_id, r.id
FROM   crm.reminders r
WHERE  r.state = 'pending'
  AND  r.due_notified_at IS NULL
  AND  r.due_at <= sqlc.arg('cutoff')::timestamptz
  AND  NOT EXISTS (SELECT 1 FROM crm.crm_leads l
                   WHERE  l.tenant_id = r.tenant_id AND l.id = r.lead_id AND l.stage = 'lost')
ORDER  BY r.due_at, r.id
LIMIT  sqlc.arg('row_limit');

-- name: ProjectLeadOwnerOnPendingReminders :execrows
-- The read-model column lead_owner_membership_id (NULL = the pool) of one lead's pending reminders, set from the
-- lead's CURRENT owner read here, in the statement, never from an event: a late, repeated or reordered delivery writes
-- the same value. One lead per transaction. Updates only the rows that differ. The lead's row is read, not locked: the
-- value is a projection that the creation path and the next owner change write again.
UPDATE crm.reminders r
SET    lead_owner_membership_id = l.assignee_membership_id
FROM   crm.crm_leads l
WHERE  r.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  r.lead_id = sqlc.arg('lead_id')::uuid
  AND  r.state = 'pending'
  AND  l.tenant_id = r.tenant_id
  AND  l.id = r.lead_id
  AND  COALESCE(r.lead_owner_membership_id, '00000000-0000-0000-0000-000000000000'::uuid) <> COALESCE(l.assignee_membership_id, '00000000-0000-0000-0000-000000000000'::uuid);


-- name: ListLeadsInScope :many
-- Of the named leads, those the caller's lead scope names: owned by one of the members, or in the pool when the scope
-- says so. The follow-ups worklist checks each page of reminders with this against the lead itself, by primary key, so
-- who may see a row never rests on the lead_owner_membership_id projection. Bounded by the page.
SELECT l.id
FROM   crm.crm_leads l
WHERE  l.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  l.id = ANY(sqlc.arg('lead_ids')::uuid[])
  AND  (l.assignee_membership_id = ANY(sqlc.arg('members')::uuid[])
        OR (sqlc.arg('pool')::bool AND l.assignee_membership_id IS NULL));
