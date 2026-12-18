-- A reminder's due notice, raised once per due time (plan W3 lists 3, Tasks 5 and 6).
--
--   crm.reminders.due_notified_at          when the due notice for the CURRENT due time was raised; NULL while it has
--                                          not been. Set under the reminder's row lock by the due scan (so two
--                                          runners notify once); cleared by a reschedule (the reminder notifies
--                                          again at its new time).
--   idx_crm_reminders_due_unnotified       the all-tenants scan's candidates: pending reminders whose notice is
--                                          not yet raised, by due time, id.
--
-- Additive: no row is rewritten (a pending reminder already past due when this lands is noticed once by the
-- first scan, which is the notice it never had).

-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.reminders ADD COLUMN due_notified_at timestamptz;

CREATE INDEX idx_crm_reminders_due_unnotified
    ON crm.reminders (due_at, id) WHERE state = 'pending' AND due_notified_at IS NULL;

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_reminders_due_unnotified;
ALTER TABLE crm.reminders DROP COLUMN due_notified_at;
