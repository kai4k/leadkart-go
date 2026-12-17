-- The lead's owner on each reminder, for the follow-ups worklist (plan W3 lists 3, fix wave 2, F1 and F2).
--
--   crm.reminders.lead_owner_membership_id   the owner of the reminder's lead; NULL = the pool (nobody owns it).
--
-- A read-model column, not reminder state: the reminder aggregate never reads or decides on it. Two writers only:
-- the reminder's creation (from the lead the create handler has locked) and the subscriber of crm.lead_assigned.v1
-- (the one event that changes a lead's owner: an assignment, a bulk call, a hand-over and an owner claim all raise it),
-- which sets it for that lead's pending reminders from the lead's current owner read at that moment, in one
-- statement. It lags the lead by seconds: the worklist never trusts it for who may see a row, it checks the page's
-- leads against the caller's scope on the lead itself.
--
--   idx_crm_reminders_pool_pending_due    the pool's pending reminders by due time, id: one seek
--   idx_crm_reminders_owner_pending_due   one owner's pending reminders by due time, id: one seek per owner
--
-- Pre-launch: no backfill. A reminder written before this migration carries NULL (the pool) until its lead's owner
-- next changes; the worklist's scope check drops it from a page it should not be on. Reset a development database.

-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.reminders ADD COLUMN lead_owner_membership_id uuid NULL;

CREATE INDEX idx_crm_reminders_pool_pending_due
    ON crm.reminders (tenant_id, due_at, id) WHERE state = 'pending' AND lead_owner_membership_id IS NULL;
CREATE INDEX idx_crm_reminders_owner_pending_due
    ON crm.reminders (tenant_id, lead_owner_membership_id, due_at, id) WHERE state = 'pending' AND lead_owner_membership_id IS NOT NULL;

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_reminders_owner_pending_due;
DROP INDEX crm.idx_crm_reminders_pool_pending_due;
ALTER TABLE crm.reminders DROP COLUMN lead_owner_membership_id;
