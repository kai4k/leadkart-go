-- ADR 0076 L6: one bulk reassignment call writes one assignment-history row per lead, and the rows
-- of one call share a batch id so "who moved these 300 leads, and why" reads as one event.
-- Single-lead assignments leave it NULL. Additive; nothing is rewritten.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE crm.assignment_history ADD COLUMN batch_id uuid;

COMMENT ON COLUMN crm.assignment_history.batch_id IS
    'Set by POST /crm/leads/bulk-assign: every history row written by one call carries the same id. NULL for a single assignment.';

-- The handover queue and the bulk call read a member''s leads by assignee.
CREATE INDEX IF NOT EXISTS idx_crm_leads_tenant_assignee
    ON crm.crm_leads (tenant_id, assignee_membership_id);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS crm.idx_crm_leads_tenant_assignee;
ALTER TABLE crm.assignment_history DROP COLUMN IF EXISTS batch_id;

-- +goose StatementEnd
