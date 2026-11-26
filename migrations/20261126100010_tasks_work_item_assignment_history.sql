-- ADR 0076 A1/A2 (G4 fix wave, I-3): every reassignment of a task is a durable, readable row, the
-- twin of crm.assignment_history: who moved the task from whom to whom, when, why and in which bulk
-- batch. Written in the SAME transaction as the move (single, bulk and "follows the lead" moves
-- alike), append-only, never updated, never deleted; a member who has left stays on the rows.
-- Additive; nothing is rewritten.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE tasks.work_item_assignment_history (
    id                       uuid        PRIMARY KEY,
    tenant_id                uuid        NOT NULL,
    work_item_id             uuid        NOT NULL,
    previous_assignee_membership_id uuid NULL,
    assignee_membership_id   uuid        NOT NULL,
    assigned_by_membership_id uuid       NOT NULL,
    reason                  text        NOT NULL DEFAULT '' CHECK (char_length(reason) <= 1000),
    batch_id                 uuid        NULL,
    assigned_at              timestamptz NOT NULL,
    created_at               timestamptz NOT NULL DEFAULT now(),
    -- same-company by construction: the task is looked up by (tenant, id)
    CONSTRAINT fk_work_item_assignment_history_item
        FOREIGN KEY (tenant_id, work_item_id) REFERENCES tasks.work_items (tenant_id, id) ON DELETE RESTRICT
);

-- A task's history, newest first (the read keyset).
CREATE INDEX idx_work_item_assignment_history_tenant_item_assigned
    ON tasks.work_item_assignment_history (tenant_id, work_item_id, assigned_at DESC, id DESC);

ALTER TABLE tasks.work_item_assignment_history ENABLE ROW LEVEL SECURITY;
ALTER TABLE tasks.work_item_assignment_history FORCE  ROW LEVEL SECURITY;

CREATE POLICY work_item_assignment_history_select ON tasks.work_item_assignment_history
    FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY work_item_assignment_history_insert ON tasks.work_item_assignment_history
    FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- Append-only: no UPDATE or DELETE policy (default deny on FORCE RLS).

COMMENT ON TABLE tasks.work_item_assignment_history IS
    'ADR 0076 A1. Append-only: one row per reassignment of a task (previous, new, by, reason, batch, when). Never updated, never deleted.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS tasks.work_item_assignment_history;

-- +goose StatementEnd
