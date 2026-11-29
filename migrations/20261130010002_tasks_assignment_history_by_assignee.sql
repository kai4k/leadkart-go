-- Leavers (ADR 0077): the auto-assign tie-break asks when a member was last given a task.
--
-- tasks.work_item_assignment_history is indexed by task (a task's own trail). "When did this member
-- last receive one" is a read by assignee, newest first, so it gets its own index instead of a scan of
-- the append-only table. Additive; nothing is backfilled.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_work_item_assignment_history_assignee_assigned
    ON tasks.work_item_assignment_history (tenant_id, assignee_membership_id, assigned_at DESC);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS tasks.idx_work_item_assignment_history_assignee_assigned;

-- +goose StatementEnd
