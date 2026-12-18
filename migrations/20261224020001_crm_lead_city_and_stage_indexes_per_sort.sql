-- Every sort of the leads list, under one city key or one stage, walks an index in that sort's order (AC3b fix wave 3, N1): a page is
-- the first rows of a range under the LIMIT, never a Sort of every lead the filter matches. Each index is its sort's company index
-- with the filter's column second: (tenant_id, <filter>, <the sort's key>, id). The filters are a city key (several cities are read one
-- city at a time and merged, at most 10) and a stage (several stages with no city, one stage at a time).
--
--   created              idx_crm_leads_tenant_city_key (the existing one) / idx_crm_leads_stage_created
--   last contacted       *_last_contacted (called leads), *_never_contacted (the null segment)
--   next follow-up       *_next_follow_up (leads with a reminder), *_no_follow_up (the null segment)
--   name                 *_name_key
--   temperature          *_temperature_rank
--
-- 13 new indexes, 14 with the existing city one (7 per filter), 1 dropped. No sort's key is a prefix of another's, so none serves two sorts (created
-- descending and ascending share one: a btree is read either way). The partial ones are the nullable sorts' two segments, as the
-- company's and the assignee's already are. The lost-leads partial index of the last migration is dropped: the stage-created index serves it. The customers' partial index (idx_crm_leads_tenant_customers_created, the ?missing= view) stays: with a small estimate for its extra filters the planner prices a Sort of the stage's bitmap under a walk of the stage-created index, which only the partial index's smaller size beats; stage converted under created order reads it.
-- Write cost: a lead insert writes 12 more index entries than before (13 new, the lost partial gone, which only lost leads wrote), and an update of city, stage,
-- last_contacted_at, next_follow_up_at, contact_name_key, temperature_rank or created_at rewrites the entries of the indexes that
-- name that column (the table's updates of other columns stay HOT-eligible only when none of these change). ADR 0089 §6 states it.
--
-- Built in the migration's transaction under lock_timeout, as every migration of this repo builds its indexes (no migration uses
-- CONCURRENTLY or NO TRANSACTION; the hot-table gate has no table marked). Nothing is rewritten.

-- +goose Up
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_leads_lost_created;

CREATE INDEX idx_crm_leads_city_last_contacted
    ON crm.crm_leads (tenant_id, city_key, last_contacted_at DESC, id DESC) WHERE last_contacted_at IS NOT NULL;
CREATE INDEX idx_crm_leads_city_never_contacted
    ON crm.crm_leads (tenant_id, city_key, id DESC) WHERE last_contacted_at IS NULL;
CREATE INDEX idx_crm_leads_city_next_follow_up
    ON crm.crm_leads (tenant_id, city_key, next_follow_up_at, id) WHERE next_follow_up_at IS NOT NULL;
CREATE INDEX idx_crm_leads_city_no_follow_up
    ON crm.crm_leads (tenant_id, city_key, id) WHERE next_follow_up_at IS NULL;
CREATE INDEX idx_crm_leads_city_name_key
    ON crm.crm_leads (tenant_id, city_key, contact_name_key, id);
CREATE INDEX idx_crm_leads_city_temperature_rank
    ON crm.crm_leads (tenant_id, city_key, temperature_rank DESC, created_at DESC, id DESC);

CREATE INDEX idx_crm_leads_stage_created
    ON crm.crm_leads (tenant_id, stage, created_at DESC, id DESC);
CREATE INDEX idx_crm_leads_stage_last_contacted
    ON crm.crm_leads (tenant_id, stage, last_contacted_at DESC, id DESC) WHERE last_contacted_at IS NOT NULL;
CREATE INDEX idx_crm_leads_stage_never_contacted
    ON crm.crm_leads (tenant_id, stage, id DESC) WHERE last_contacted_at IS NULL;
CREATE INDEX idx_crm_leads_stage_next_follow_up
    ON crm.crm_leads (tenant_id, stage, next_follow_up_at, id) WHERE next_follow_up_at IS NOT NULL;
CREATE INDEX idx_crm_leads_stage_no_follow_up
    ON crm.crm_leads (tenant_id, stage, id) WHERE next_follow_up_at IS NULL;
CREATE INDEX idx_crm_leads_stage_name_key
    ON crm.crm_leads (tenant_id, stage, contact_name_key, id);
CREATE INDEX idx_crm_leads_stage_temperature_rank
    ON crm.crm_leads (tenant_id, stage, temperature_rank DESC, created_at DESC, id DESC);

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_leads_stage_temperature_rank;
DROP INDEX crm.idx_crm_leads_stage_name_key;
DROP INDEX crm.idx_crm_leads_stage_no_follow_up;
DROP INDEX crm.idx_crm_leads_stage_next_follow_up;
DROP INDEX crm.idx_crm_leads_stage_never_contacted;
DROP INDEX crm.idx_crm_leads_stage_last_contacted;
DROP INDEX crm.idx_crm_leads_stage_created;
DROP INDEX crm.idx_crm_leads_city_temperature_rank;
DROP INDEX crm.idx_crm_leads_city_name_key;
DROP INDEX crm.idx_crm_leads_city_no_follow_up;
DROP INDEX crm.idx_crm_leads_city_next_follow_up;
DROP INDEX crm.idx_crm_leads_city_never_contacted;
DROP INDEX crm.idx_crm_leads_city_last_contacted;
CREATE INDEX idx_crm_leads_lost_created
    ON crm.crm_leads (tenant_id, created_at DESC, id DESC) WHERE stage = 'lost';
