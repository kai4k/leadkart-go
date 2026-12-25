-- Recurring task series (PBI-31): the definition the series scan turns into one work item per occurrence.
-- A series is paused, never deleted.
-- Re-runnable: the production checklist's privilege repair runs this Up again.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE IF NOT EXISTS tasks.task_series (
    id                       uuid        PRIMARY KEY,
    tenant_id                uuid        NOT NULL,
    title                    text        NOT NULL,
    description              text        NOT NULL DEFAULT '',
    type                     text        NOT NULL,
    priority                 text        NOT NULL,
    assignee_membership_id   uuid        NOT NULL,
    review_required          boolean     NOT NULL DEFAULT false,
    reviewer_membership_id   uuid        NULL,
    recurrence               text        NOT NULL CHECK (recurrence IN ('daily', 'weekly', 'monthly')),
    weekdays                 smallint[]  NOT NULL DEFAULT '{}',
    month_day                smallint    NOT NULL DEFAULT 0 CHECK (month_day BETWEEN 0 AND 31),
    due_minute               integer     NOT NULL CHECK (due_minute BETWEEN 0 AND 1439),
    starts_on                date        NOT NULL,
    ends_on                  date        NULL,
    next_on                  date        NOT NULL,
    active                   boolean     NOT NULL DEFAULT true,
    paused_at                timestamptz NULL,
    paused_by                uuid        NULL,
    created_by_membership_id uuid        NOT NULL,
    created_at               timestamptz NOT NULL,
    updated_at               timestamptz NOT NULL DEFAULT now(),
    title_key                text GENERATED ALWAYS AS (left(lower(title), 80)) STORED COLLATE "C",
    CONSTRAINT chk_task_series_reviewer CHECK (review_required = (reviewer_membership_id IS NOT NULL)),
    CONSTRAINT chk_task_series_ends CHECK (ends_on IS NULL OR ends_on >= starts_on)
);

-- The scan: every company's due series.
CREATE INDEX IF NOT EXISTS idx_tasks_series_due
    ON tasks.task_series (next_on, tenant_id, id) WHERE active;
-- The two sorts of the company's list.
CREATE INDEX IF NOT EXISTS idx_tasks_series_next
    ON tasks.task_series (tenant_id, next_on, id);
CREATE INDEX IF NOT EXISTS idx_tasks_series_title
    ON tasks.task_series (tenant_id, title_key, id);

ALTER TABLE tasks.task_series ENABLE ROW LEVEL SECURITY;
ALTER TABLE tasks.task_series FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tasks_task_series_select ON tasks.task_series;
CREATE POLICY tasks_task_series_select ON tasks.task_series FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS tasks_task_series_insert ON tasks.task_series;
CREATE POLICY tasks_task_series_insert ON tasks.task_series FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
DROP POLICY IF EXISTS tasks_task_series_update ON tasks.task_series;
CREATE POLICY tasks_task_series_update ON tasks.task_series FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE tasks.task_series IS
    'Recurring task definitions; the series scan raises one work item per occurrence. Paused, never deleted.';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE ON tasks.task_series TO leadkart_app;
        REVOKE DELETE ON tasks.task_series FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a row exists. is_platform lets the check see
-- every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM tasks.task_series) THEN
        RAISE EXCEPTION 'migration 20261231900503 down: task series exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP TABLE tasks.task_series;
-- +goose StatementEnd
