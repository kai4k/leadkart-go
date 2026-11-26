-- ADR 0076 W7 (second half): a task raised for a CRM lead keeps a link to that lead, so when the
-- lead is reassigned the lead's open tasks move with it. A soft cross-module reference (no foreign
-- key: the lead lives in the CRM schema). NULL for a task that belongs to no lead. Additive;
-- nothing is rewritten and nothing is deleted.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE tasks.work_items ADD COLUMN lead_id uuid;

COMMENT ON COLUMN tasks.work_items.lead_id IS
    'The CRM lead this task is about (crm.crm_leads.id; soft reference). Set by the auto-create paths; the open tasks of a reassigned lead follow it (ADR 0076 W7). NULL = no lead.';

CREATE INDEX IF NOT EXISTS idx_tasks_work_items_tenant_lead
    ON tasks.work_items (tenant_id, lead_id)
    WHERE lead_id IS NOT NULL;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_lead;
ALTER TABLE tasks.work_items DROP COLUMN IF EXISTS lead_id;

-- +goose StatementEnd
