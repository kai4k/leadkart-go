-- Leavers (ADR 0077): a deactivation made by platform staff is stamped with the staff member.
--
-- The assignment histories of leads, reminders and tasks required a member of the company in
-- assigned_by_membership_id, so a handover the platform started (an operator in a foreign company, an
-- impersonation session: no member of the company acted) could only stamp the leaver. Each now carries
-- either the member or, for platform staff, act_operator_id (the operator's person, the platform's own
-- trail: the company-facing reads show "support", never the operator), and a CHECK makes it exactly one.
-- identity.reporting_line_history has had the same shape since ADR 0076 L12. No foreign key to the
-- operator's person: the history tables of CRM and Tasks name members by id alone, and a person lives in
-- identity.
--
-- Additive: the new column is nullable, the old one stops being required, every existing row has a
-- member. member_handovers names the operator too, for the same trail.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE crm.assignment_history
    ALTER COLUMN assigned_by_membership_id DROP NOT NULL,
    ADD COLUMN act_operator_id uuid NULL,
    ADD CONSTRAINT ck_assignment_history_one_actor
        CHECK ((assigned_by_membership_id IS NULL) <> (act_operator_id IS NULL));

ALTER TABLE crm.reminder_assignment_history
    ALTER COLUMN assigned_by_membership_id DROP NOT NULL,
    ADD COLUMN act_operator_id uuid NULL,
    ADD CONSTRAINT ck_reminder_assignment_history_one_actor
        CHECK ((assigned_by_membership_id IS NULL) <> (act_operator_id IS NULL));

ALTER TABLE tasks.work_item_assignment_history
    ALTER COLUMN assigned_by_membership_id DROP NOT NULL,
    ADD COLUMN act_operator_id uuid NULL,
    ADD CONSTRAINT ck_work_item_assignment_history_one_actor
        CHECK ((assigned_by_membership_id IS NULL) <> (act_operator_id IS NULL));

ALTER TABLE identity.member_handovers
    ADD COLUMN act_operator_id uuid NULL REFERENCES identity.persons (id);

COMMENT ON COLUMN crm.assignment_history.act_operator_id IS
    'The platform person behind a move made by platform staff (assigned_by_membership_id is then NULL). Platform trail only.';
COMMENT ON COLUMN crm.reminder_assignment_history.act_operator_id IS
    'The platform person behind a move made by platform staff (assigned_by_membership_id is then NULL). Platform trail only.';
COMMENT ON COLUMN tasks.work_item_assignment_history.act_operator_id IS
    'The platform person behind a move made by platform staff (assigned_by_membership_id is then NULL). Platform trail only.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE identity.member_handovers DROP COLUMN IF EXISTS act_operator_id;

-- History is never deleted: a Down with staff-stamped rows in a table fails at SET NOT NULL, on purpose.
ALTER TABLE tasks.work_item_assignment_history
    DROP CONSTRAINT IF EXISTS ck_work_item_assignment_history_one_actor,
    DROP COLUMN IF EXISTS act_operator_id,
    ALTER COLUMN assigned_by_membership_id SET NOT NULL;

ALTER TABLE crm.reminder_assignment_history
    DROP CONSTRAINT IF EXISTS ck_reminder_assignment_history_one_actor,
    DROP COLUMN IF EXISTS act_operator_id,
    ALTER COLUMN assigned_by_membership_id SET NOT NULL;

ALTER TABLE crm.assignment_history
    DROP CONSTRAINT IF EXISTS ck_assignment_history_one_actor,
    DROP COLUMN IF EXISTS act_operator_id,
    ALTER COLUMN assigned_by_membership_id SET NOT NULL;

-- +goose StatementEnd
