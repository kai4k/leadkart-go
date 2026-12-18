-- LeadKart Go — a company's lost leads, read in created order (CRM lists part B fix wave 3, re-review M1).
--
-- idx_crm_leads_lost (tenant, id) answers the due scan's probe of one lead, but it holds the lost leads in id order,
-- so a list filtered to the lost stage read all of them and sorted them by created time. This index is the same
-- set (partial: only lost leads carry an entry) newest first, so that list seeks and stops at the page.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_crm_leads_lost_created
    ON crm.crm_leads (tenant_id, created_at DESC, id DESC) WHERE stage = 'lost';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX crm.idx_crm_leads_lost_created;
-- +goose StatementEnd
