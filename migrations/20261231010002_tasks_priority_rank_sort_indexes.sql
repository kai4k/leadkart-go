-- +goose Up
-- +goose StatementBegin

-- The task list sorts by due date, creation time or priority. Priority is text, so its rank is a
-- generated column an index can order by (urgent 4, high 3, medium 2, low 1).
ALTER TABLE tasks.work_items
    ADD COLUMN IF NOT EXISTS priority_rank bigint NOT NULL
    GENERATED ALWAYS AS (CASE priority WHEN 'urgent' THEN 4 WHEN 'high' THEN 3 WHEN 'medium' THEN 2 ELSE 1 END) STORED;

-- One index per walk of the list (LIST SCAN BUDGET): the company, one assignee, one assigner and one
-- customer, each in each sort's order. The company's due order is idx_tasks_tenant_due_id already
-- (read backwards for ascending).
CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_created
    ON tasks.work_items (tenant_id, created_at, id) WHERE NOT is_deleted;
CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_priority
    ON tasks.work_items (tenant_id, priority_rank, due_at, id) WHERE NOT is_deleted;

-- priority_rank > 0 holds for every row and is written by the assignee walks alone: without it these indexes also
-- answer the hand-over reads of open tasks, which then walk finished tasks past idx_tasks_assignee_due.
CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_assignee_due
    ON tasks.work_items (tenant_id, assigned_to_membership_id, due_at, id) WHERE NOT is_deleted AND priority_rank > 0;
CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_assignee_created
    ON tasks.work_items (tenant_id, assigned_to_membership_id, created_at, id) WHERE NOT is_deleted AND priority_rank > 0;
CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_assignee_priority
    ON tasks.work_items (tenant_id, assigned_to_membership_id, priority_rank, due_at, id) WHERE NOT is_deleted AND priority_rank > 0;

CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_assigner_due
    ON tasks.work_items (tenant_id, assigned_by_membership_id, due_at, id) WHERE NOT is_deleted;
CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_assigner_created
    ON tasks.work_items (tenant_id, assigned_by_membership_id, created_at, id) WHERE NOT is_deleted;
CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_assigner_priority
    ON tasks.work_items (tenant_id, assigned_by_membership_id, priority_rank, due_at, id) WHERE NOT is_deleted;

CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_lead_due
    ON tasks.work_items (tenant_id, lead_id, due_at, id) WHERE lead_id IS NOT NULL AND NOT is_deleted;
CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_lead_created
    ON tasks.work_items (tenant_id, lead_id, created_at, id) WHERE lead_id IS NOT NULL AND NOT is_deleted;
CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_lead_priority
    ON tasks.work_items (tenant_id, lead_id, priority_rank, due_at, id) WHERE lead_id IS NOT NULL AND NOT is_deleted;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_lead_priority;
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_lead_created;
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_lead_due;
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_assigner_priority;
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_assigner_created;
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_assigner_due;
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_assignee_priority;
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_assignee_created;
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_assignee_due;
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_priority;
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_created;
ALTER TABLE tasks.work_items DROP COLUMN IF EXISTS priority_rank;

-- +goose StatementEnd
