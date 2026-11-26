-- G5b LB-1: the unassigned pool as a list filter.
--
-- GET /crm/leads?unassigned=true walks the company's leads that have no assignee, newest first. The
-- pool is a small slice of the table (a lead leaves it on its first assignment), so a partial index
-- keeps the keyset walk to those rows only; the statement carries the predicate as a literal
-- (ListUnassignedCrmLeadsPage), so a generic plan can prove the index applies.
--
-- Additive; no row is rewritten.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_crm_leads_tenant_unassigned_created
    ON crm.crm_leads (tenant_id, created_at DESC, id DESC)
    WHERE assignee_membership_id IS NULL;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS crm.idx_crm_leads_tenant_unassigned_created;

-- +goose StatementEnd
