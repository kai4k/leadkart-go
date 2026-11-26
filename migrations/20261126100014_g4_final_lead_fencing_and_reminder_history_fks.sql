-- G4 final review fix wave.
--
-- M-6: a per-lead fencing token. The Tasks watermark used to order lead-assigned events by the
-- API server's wall clock; two servers whose clocks differ by more than the gap between two
-- reassignments ordered them wrongly. crm.crm_leads.assignment_version advances by one on every real
-- assignment, in the same transaction and under the same row lock as the assignment, so it orders
-- them exactly; the event carries it and tasks.lead_owner remembers the newest applied.
--
-- M-10: crm.reminder_assignment_history keyed its reminder by id alone and its lead by nothing. Both
-- are now same-company composite foreign keys, like the Tasks twin, so a row can never point at
-- another company's reminder or lead.
--
-- Additive; no existing row is rewritten (pre-launch: nothing live to backfill).

-- +goose Up
-- +goose StatementBegin

ALTER TABLE crm.crm_leads
    ADD COLUMN assignment_version bigint NOT NULL DEFAULT 0;

COMMENT ON COLUMN crm.crm_leads.assignment_version IS
    'ADR 0076 W7 fencing token: +1 on every real assignment, under the lead row lock. Consumers order lead-assigned events by it.';

ALTER TABLE tasks.lead_owner
    ADD COLUMN assignment_version bigint NOT NULL DEFAULT 0;

COMMENT ON COLUMN tasks.lead_owner.assignment_version IS
    'The newest crm.lead_assigned.v1 assignment_version applied for the lead; an event with a lower or equal one is stale.';

ALTER TABLE crm.reminders
    ADD CONSTRAINT uq_crm_reminders_id_tenant UNIQUE (id, tenant_id);

ALTER TABLE crm.reminder_assignment_history
    DROP CONSTRAINT reminder_assignment_history_reminder_id_fkey,
    ADD CONSTRAINT fk_reminder_assignment_history_reminder
        FOREIGN KEY (reminder_id, tenant_id) REFERENCES crm.reminders (id, tenant_id) ON DELETE RESTRICT,
    ADD CONSTRAINT fk_reminder_assignment_history_lead
        FOREIGN KEY (lead_id, tenant_id) REFERENCES crm.crm_leads (id, tenant_id) ON DELETE RESTRICT;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE crm.reminder_assignment_history
    DROP CONSTRAINT IF EXISTS fk_reminder_assignment_history_lead,
    DROP CONSTRAINT IF EXISTS fk_reminder_assignment_history_reminder,
    ADD CONSTRAINT reminder_assignment_history_reminder_id_fkey
        FOREIGN KEY (reminder_id) REFERENCES crm.reminders (id) ON DELETE RESTRICT;

ALTER TABLE crm.reminders DROP CONSTRAINT IF EXISTS uq_crm_reminders_id_tenant;
ALTER TABLE tasks.lead_owner DROP COLUMN IF EXISTS assignment_version;
ALTER TABLE crm.crm_leads DROP COLUMN IF EXISTS assignment_version;

-- +goose StatementEnd
