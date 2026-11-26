-- ADR 0076 L4: while a reminder's assignee has left, the nearest active manager is responsible for
-- it, recorded on the reminder itself (the mature-lead scan writes it at creation, a periodic
-- sweep keeps it current). The assignee column is never rewritten: the trail still reads "X's
-- reminder", and reassigning the lead hands the reminder to the new assignee and clears this column.
-- NULL = the assignee is active. Additive; nothing is rewritten and nothing is deleted.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE crm.reminders ADD COLUMN responsible_membership_id uuid;

COMMENT ON COLUMN crm.reminders.responsible_membership_id IS
    'The assignee''s nearest active manager while the assignee has left (ADR 0076 L4); NULL while the assignee is active. Cleared when the reminder follows its lead to a new assignee.';

CREATE INDEX IF NOT EXISTS idx_crm_reminders_pending_responsible_due
    ON crm.reminders (tenant_id, responsible_membership_id, due_at, id)
    WHERE state = 'pending' AND responsible_membership_id IS NOT NULL;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS crm.idx_crm_reminders_pending_responsible_due;
ALTER TABLE crm.reminders DROP COLUMN IF EXISTS responsible_membership_id;

-- +goose StatementEnd
