-- ADR 0076 W7 (G4 fix wave, I-3): when a reminder follows its lead to the lead's new assignee, the
-- move is a durable, readable row: who moved it from whom to whom, when, why and in which bulk
-- batch. Written in the SAME transaction as the move, append-only, never updated, never deleted;
-- members who have left stay on the rows. Additive; nothing is rewritten.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE crm.reminder_assignment_history (
    id                       uuid        PRIMARY KEY,
    tenant_id                uuid        NOT NULL,
    reminder_id              uuid        NOT NULL REFERENCES crm.reminders(id) ON DELETE RESTRICT,
    lead_id                  uuid        NOT NULL,
    previous_assignee_membership_id uuid NOT NULL,
    assignee_membership_id   uuid        NOT NULL,
    assigned_by_membership_id uuid       NOT NULL,
    reason                  text        NOT NULL DEFAULT '' CHECK (char_length(reason) <= 1000),
    batch_id                 uuid        NULL,
    assigned_at              timestamptz NOT NULL,
    created_at               timestamptz NOT NULL DEFAULT now()
);

-- A lead's reminder moves, newest first (the read follows the lead's scope).
CREATE INDEX idx_reminder_assignment_history_tenant_lead_assigned
    ON crm.reminder_assignment_history (tenant_id, lead_id, assigned_at DESC, id DESC);

ALTER TABLE crm.reminder_assignment_history ENABLE ROW LEVEL SECURITY;
ALTER TABLE crm.reminder_assignment_history FORCE  ROW LEVEL SECURITY;

CREATE POLICY reminder_assignment_history_select ON crm.reminder_assignment_history
    FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY reminder_assignment_history_insert ON crm.reminder_assignment_history
    FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- Append-only: no UPDATE or DELETE policy (default deny on FORCE RLS).

COMMENT ON TABLE crm.reminder_assignment_history IS
    'ADR 0076 W7. Append-only: one row per move of a reminder to a lead''s new assignee. Never updated, never deleted.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS crm.reminder_assignment_history;

-- +goose StatementEnd
