-- The indexes behind the Leads list sorts (plan W3 lists 3, Task 3). Every sort walks an index in its own
-- order and stops at the page, for the company and, per member, for a scoped caller (one page per member
-- through that member's range, merged). A nullable sort keeps its non-null rows and its null rows in
-- partial indexes of their own, so each segment is read from an index too. Plain btree comparisons on
-- timestamptz, text, smallint and uuid are leakproof, so the indexes serve behind row-level security.
--
-- The name-key indexes gain the id: the name sort's keyset is (contact_name_key, id), which the old
-- (tenant_id, contact_name_key) index could not walk in order. The directory search keeps being served by
-- the same index (an equality or range on the key reads a prefix of it).
--
-- Additive except the two replaced name-key indexes; no row is rewritten.

-- +goose Up
SET LOCAL lock_timeout = '5s';

-- created, company: created:desc, and :asc by the backward walk
CREATE INDEX idx_crm_leads_tenant_created
    ON crm.crm_leads (tenant_id, created_at DESC, id DESC);

-- last contacted: contacted leads by time, never-contacted leads by id (their segment's order)
CREATE INDEX idx_crm_leads_tenant_last_contacted
    ON crm.crm_leads (tenant_id, last_contacted_at DESC, id DESC) WHERE last_contacted_at IS NOT NULL;
CREATE INDEX idx_crm_leads_tenant_never_contacted
    ON crm.crm_leads (tenant_id, id DESC) WHERE last_contacted_at IS NULL;
CREATE INDEX idx_crm_leads_assignee_last_contacted
    ON crm.crm_leads (tenant_id, assignee_membership_id, last_contacted_at DESC, id DESC) WHERE last_contacted_at IS NOT NULL;
CREATE INDEX idx_crm_leads_assignee_never_contacted
    ON crm.crm_leads (tenant_id, assignee_membership_id, id DESC) WHERE last_contacted_at IS NULL;

-- next follow-up: leads with a pending reminder by due time, the rest by id
CREATE INDEX idx_crm_leads_tenant_next_follow_up
    ON crm.crm_leads (tenant_id, next_follow_up_at, id) WHERE next_follow_up_at IS NOT NULL;
CREATE INDEX idx_crm_leads_tenant_no_follow_up
    ON crm.crm_leads (tenant_id, id) WHERE next_follow_up_at IS NULL;
CREATE INDEX idx_crm_leads_assignee_next_follow_up
    ON crm.crm_leads (tenant_id, assignee_membership_id, next_follow_up_at, id) WHERE next_follow_up_at IS NOT NULL;
CREATE INDEX idx_crm_leads_assignee_no_follow_up
    ON crm.crm_leads (tenant_id, assignee_membership_id, id) WHERE next_follow_up_at IS NULL;

-- name: the keyset (contact_name_key, id), replacing the two key-only indexes
CREATE INDEX idx_crm_leads_tenant_name_key_id
    ON crm.crm_leads (tenant_id, contact_name_key, id);
CREATE INDEX idx_crm_leads_tenant_assignee_name_key_id
    ON crm.crm_leads (tenant_id, assignee_membership_id, contact_name_key, id);
DROP INDEX crm.idx_crm_leads_tenant_name_key;
DROP INDEX crm.idx_crm_leads_tenant_assignee_name_key;

-- temperature: hottest first, then newest
CREATE INDEX idx_crm_leads_tenant_temperature_rank
    ON crm.crm_leads (tenant_id, temperature_rank DESC, created_at DESC, id DESC);
CREATE INDEX idx_crm_leads_assignee_temperature_rank
    ON crm.crm_leads (tenant_id, assignee_membership_id, temperature_rank DESC, created_at DESC, id DESC);

-- +goose Down
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_crm_leads_tenant_name_key ON crm.crm_leads (tenant_id, contact_name_key);
CREATE INDEX idx_crm_leads_tenant_assignee_name_key ON crm.crm_leads (tenant_id, assignee_membership_id, contact_name_key);
DROP INDEX crm.idx_crm_leads_assignee_temperature_rank;
DROP INDEX crm.idx_crm_leads_tenant_temperature_rank;
DROP INDEX crm.idx_crm_leads_tenant_assignee_name_key_id;
DROP INDEX crm.idx_crm_leads_tenant_name_key_id;
DROP INDEX crm.idx_crm_leads_assignee_no_follow_up;
DROP INDEX crm.idx_crm_leads_assignee_next_follow_up;
DROP INDEX crm.idx_crm_leads_tenant_no_follow_up;
DROP INDEX crm.idx_crm_leads_tenant_next_follow_up;
DROP INDEX crm.idx_crm_leads_assignee_never_contacted;
DROP INDEX crm.idx_crm_leads_assignee_last_contacted;
DROP INDEX crm.idx_crm_leads_tenant_never_contacted;
DROP INDEX crm.idx_crm_leads_tenant_last_contacted;
DROP INDEX crm.idx_crm_leads_tenant_created;
