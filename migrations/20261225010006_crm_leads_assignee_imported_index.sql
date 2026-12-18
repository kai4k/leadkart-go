-- +goose Up
-- +goose StatementBegin
-- The imported slice of one member's leads (?source=imported for a rep or team), newest first, in index order:
-- the twin of idx_crm_leads_tenant_imported_created for the per-member arm of a scoped list.
CREATE INDEX idx_crm_leads_tenant_assignee_imported_created
    ON crm.crm_leads (tenant_id, assignee_membership_id, created_at DESC, id DESC)
    WHERE import_id IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX crm.idx_crm_leads_tenant_assignee_imported_created;
-- +goose StatementEnd
