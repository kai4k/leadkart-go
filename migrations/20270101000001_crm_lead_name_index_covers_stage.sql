-- The all-scope name search returns ids of leads that are not merged. Postgres 19 skips over stage inside
-- idx_crm_leads_stage_name_key, which holds every column the search reads, so it read that index and sorted
-- every match instead of stopping at the limit. With stage carried in the name index the search reads it
-- alone, in name order.

-- +goose Up
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_leads_tenant_name_key_id;
CREATE INDEX idx_crm_leads_tenant_name_key_id
    ON crm.crm_leads (tenant_id, contact_name_key, id) INCLUDE (stage);

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_leads_tenant_name_key_id;
CREATE INDEX idx_crm_leads_tenant_name_key_id
    ON crm.crm_leads (tenant_id, contact_name_key, id);
