-- Indexes the fix wave's gates asked for (plan W3 lists 3, fix wave 1).
--
--   idx_crm_leads_pool_name_key_id    a scope that sees the unassigned pool searches it by name prefix: the pool's own
--                                     leads in name-key order (partial: only unassigned leads carry an entry)
--   idx_crm_leads_pool_phone_key      the same by phone prefix
--
-- Additive: no row is rewritten.

-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_crm_leads_pool_name_key_id
    ON crm.crm_leads (tenant_id, contact_name_key, id) WHERE assignee_membership_id IS NULL;
CREATE INDEX idx_crm_leads_pool_phone_key
    ON crm.crm_leads (tenant_id, phone_key, id) WHERE assignee_membership_id IS NULL;

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_leads_pool_phone_key;
DROP INDEX crm.idx_crm_leads_pool_name_key_id;
