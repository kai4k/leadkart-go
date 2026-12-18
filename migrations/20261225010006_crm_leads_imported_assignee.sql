-- LeadKart Go — one member's imported leads, read in order (CRM lists part B fix wave 2, re-review N2).
--
-- A partial index's predicate carries no statistics, so a per-member read of the imported slice was priced from
-- the member's whole book and the planner sorted what it found. imported_assignee_membership_id is the owner of an
-- imported lead (NULL for any other lead), stored, so the index over it is a plain one whose column the planner has
-- statistics on: the scoped imported read seeks (tenant, member) and reads newest first, whatever the owners look like.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.crm_leads
    ADD COLUMN imported_assignee_membership_id uuid
        GENERATED ALWAYS AS (CASE WHEN import_id IS NOT NULL THEN assignee_membership_id END) STORED;

CREATE INDEX idx_crm_leads_tenant_imported_assignee_created
    ON crm.crm_leads (tenant_id, imported_assignee_membership_id, created_at DESC, id DESC);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX crm.idx_crm_leads_tenant_imported_assignee_created;
ALTER TABLE crm.crm_leads DROP COLUMN imported_assignee_membership_id;
-- +goose StatementEnd
