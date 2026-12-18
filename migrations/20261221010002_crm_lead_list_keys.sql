-- The columns the Leads list sorts and searches by (plan W3 lists 3, Tasks 1 to 4).
--
--   last_contacted_at, next_follow_up_at  projections, kept by in-module subscribers on CRM's own events
--                                         (SetLeadLastContacted, RecomputeLeadNextFollowUp); never written
--                                         by UpdateCrmLead and never held by the CrmLead aggregate. NULL =
--                                         never contacted / no pending reminder: a nullable sort walks the
--                                         null rows as their own segment, never as a placeholder date.
--   phone_key, city_key, gstin_key        generated search keys, byte-ordered (COLLATE "C") so a prefix is a
--                                         range an index serves: right(phone_e164, 10), lower(btrim(city)),
--                                         upper(btrim(gstin)).
--   temperature_rank                      hot 3, warm 2, cold 1, dead 0.
--
-- Pre-launch: no backfill of the two projections (a lead without a call log has none to project).
--
-- This migration REWRITES crm.crm_leads: the four STORED generated columns are computed for every row, under an ACCESS
-- EXCLUSIVE lock held until the rewrite ends, so reads and writes of leads wait meanwhile. Pre-launch the table is
-- small; run it in a quiet window, and never against a large table without a plan. lock_timeout makes it give up
-- instead of queueing behind a long transaction (and blocking everything behind itself).

-- +goose Up
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin

ALTER TABLE crm.crm_leads
    ADD COLUMN last_contacted_at timestamptz,
    ADD COLUMN next_follow_up_at timestamptz,
    ADD COLUMN phone_key text COLLATE "C" GENERATED ALWAYS AS (right(phone_e164, 10)) STORED,
    ADD COLUMN city_key text COLLATE "C" GENERATED ALWAYS AS (lower(btrim(city))) STORED,
    ADD COLUMN gstin_key text COLLATE "C" GENERATED ALWAYS AS (upper(btrim(gstin))) STORED,
    ADD COLUMN temperature_rank smallint GENERATED ALWAYS AS (
        CASE temperature WHEN 'hot' THEN 3 WHEN 'warm' THEN 2 WHEN 'cold' THEN 1 ELSE 0 END) STORED;

COMMENT ON COLUMN crm.crm_leads.last_contacted_at IS
    'When the lead was last called (the latest call log); NULL = never contacted. A projection written only by SetLeadLastContacted.';
COMMENT ON COLUMN crm.crm_leads.next_follow_up_at IS
    'The earliest due time of the lead''s pending reminders; NULL = none pending. A projection written only by RecomputeLeadNextFollowUp.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE crm.crm_leads
    DROP COLUMN IF EXISTS temperature_rank,
    DROP COLUMN IF EXISTS gstin_key,
    DROP COLUMN IF EXISTS city_key,
    DROP COLUMN IF EXISTS phone_key,
    DROP COLUMN IF EXISTS next_follow_up_at,
    DROP COLUMN IF EXISTS last_contacted_at;

-- +goose StatementEnd
