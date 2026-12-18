-- The leads list's selective filters walk their own index in the default sort's order (created, newest first), so a page
-- is the first rows of a walk under the LIMIT, never a Sort of every match (the stronger SortGate of AC3b refuses that).
--
--   idx_crm_leads_tenant_city_key   (tenant_id, city_key) gains the keyset: a company's leads of one city key, newest first
--   idx_crm_leads_lost_created      the lost leads of a company, newest first (partial: only lost leads carry an entry);
--                                   idx_crm_leads_lost stays, the due scan probes it by id
--
-- Additive except the replaced city index; no row is rewritten.

-- +goose Up
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_leads_tenant_city_key;
CREATE INDEX idx_crm_leads_tenant_city_key
    ON crm.crm_leads (tenant_id, city_key, created_at DESC, id DESC);

CREATE INDEX idx_crm_leads_lost_created
    ON crm.crm_leads (tenant_id, created_at DESC, id DESC) WHERE stage = 'lost';

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_leads_lost_created;
DROP INDEX crm.idx_crm_leads_tenant_city_key;
CREATE INDEX idx_crm_leads_tenant_city_key
    ON crm.crm_leads (tenant_id, city_key);
