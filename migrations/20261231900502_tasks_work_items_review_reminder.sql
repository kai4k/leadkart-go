-- Widens the state CHECK (ADR 0077: work under review is handed on with the rest).
-- Task review (state in_review), the reminder before due, and the link from a work item to the
-- recurring series that raised it.
-- +goose Up
-- +goose StatementBegin
ALTER TABLE tasks.work_items
    ADD COLUMN review_required        boolean     NOT NULL DEFAULT false,
    ADD COLUMN reviewer_membership_id uuid        NULL,
    ADD COLUMN reviews                jsonb       NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN remind_before_minutes  integer     NOT NULL DEFAULT 0 CHECK (remind_before_minutes IN (0, 15, 60, 1440)),
    ADD COLUMN reminded_at            timestamptz NULL,
    ADD COLUMN series_id              uuid        NULL,
    ADD COLUMN series_occurrence_date date        NULL,
    ADD CONSTRAINT chk_review_reviewer CHECK (review_required = (reviewer_membership_id IS NOT NULL)),
    ADD CONSTRAINT chk_series_occurrence CHECK ((series_id IS NULL) = (series_occurrence_date IS NULL)),
    DROP CONSTRAINT work_items_state_check,
    ADD CONSTRAINT work_items_state_check CHECK (state IN ('pending','in_progress','in_review','completed','overdue','cancelled'));

DROP INDEX tasks.uq_tasks_source_open;
CREATE UNIQUE INDEX uq_tasks_source_open
    ON tasks.work_items (tenant_id, source_entity_type, source_entity_id)
    WHERE NOT is_deleted
      AND source_entity_type IS NOT NULL
      AND source_entity_id   IS NOT NULL
      AND state IN ('pending', 'in_progress', 'in_review');

DROP INDEX tasks.idx_tasks_assignee_due;
CREATE INDEX idx_tasks_assignee_due
    ON tasks.work_items (tenant_id, assigned_to_membership_id, due_at)
    WHERE NOT is_deleted AND state IN ('pending', 'in_progress', 'in_review', 'overdue');

DROP INDEX tasks.idx_tasks_tenant_open_due_id;
CREATE INDEX idx_tasks_tenant_open_due_id
    ON tasks.work_items (tenant_id, due_at DESC, id DESC)
    WHERE NOT is_deleted AND state IN ('pending', 'in_progress', 'in_review', 'overdue');

CREATE INDEX idx_tasks_work_items_review
    ON tasks.work_items (tenant_id, reviewer_membership_id, due_at, id)
    WHERE state = 'in_review';

CREATE INDEX idx_tasks_work_items_remind
    ON tasks.work_items (due_at, id)
    WHERE reminded_at IS NULL AND remind_before_minutes > 0 AND state IN ('pending', 'in_progress') AND NOT is_deleted;

CREATE UNIQUE INDEX uq_tasks_series_occurrence
    ON tasks.work_items (tenant_id, series_id, series_occurrence_date)
    WHERE NOT is_deleted AND series_id IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX tasks.uq_tasks_series_occurrence;
DROP INDEX tasks.idx_tasks_work_items_remind;
DROP INDEX tasks.idx_tasks_work_items_review;
UPDATE tasks.work_items SET state = 'in_progress' WHERE state = 'in_review';
ALTER TABLE tasks.work_items
    DROP CONSTRAINT work_items_state_check,
    ADD CONSTRAINT work_items_state_check CHECK (state IN ('pending','in_progress','completed','overdue','cancelled')),
    DROP CONSTRAINT chk_review_reviewer,
    DROP CONSTRAINT chk_series_occurrence,
    DROP COLUMN review_required,
    DROP COLUMN reviewer_membership_id,
    DROP COLUMN reviews,
    DROP COLUMN remind_before_minutes,
    DROP COLUMN reminded_at,
    DROP COLUMN series_id,
    DROP COLUMN series_occurrence_date;
DROP INDEX tasks.uq_tasks_source_open;
CREATE UNIQUE INDEX uq_tasks_source_open
    ON tasks.work_items (tenant_id, source_entity_type, source_entity_id)
    WHERE NOT is_deleted
      AND source_entity_type IS NOT NULL
      AND source_entity_id   IS NOT NULL
      AND state IN ('pending', 'in_progress');
DROP INDEX tasks.idx_tasks_assignee_due;
CREATE INDEX idx_tasks_assignee_due
    ON tasks.work_items (tenant_id, assigned_to_membership_id, due_at)
    WHERE NOT is_deleted AND state IN ('pending', 'in_progress', 'overdue');
DROP INDEX tasks.idx_tasks_tenant_open_due_id;
CREATE INDEX idx_tasks_tenant_open_due_id
    ON tasks.work_items (tenant_id, due_at DESC, id DESC)
    WHERE NOT is_deleted AND state IN ('pending', 'in_progress', 'overdue');
-- +goose StatementEnd
