-- Browse shows a company a lead it has not bought: the masked name and the masked pincode are columns of the lead, written
-- by the application when the lead is published (platformlead.MaskName / MaskPincode), so the browse statements never
-- select the real name or the full pincode and no reader can leak them (review finding I7). Rows that exist keep the empty
-- default: this is pre-launch and development databases are recreated; a lead published by this code carries both.
--
-- It also drops the six indexes of the old browse, which filtered one column set at a time over verified_at and the state,
-- district, business and compliance columns. The new browse reads one partial index per sort (created in
-- 20261226010003) and filters on the rows it walks; its plan gate (TestBrowseStatements_WalkTheirSortIndex) requires every
-- statement, custom plan, to read exactly its own sort index and no other, and no other statement of the module reads
-- platform_leads by anything but its id, so these six serve nothing and every lead write pays for them.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE platform.platform_leads
    ADD COLUMN IF NOT EXISTS masked_name    text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS masked_pincode text NOT NULL DEFAULT '';

DROP INDEX IF EXISTS platform.idx_pl_verified_keyset;
DROP INDEX IF EXISTS platform.idx_pl_state_city;
DROP INDEX IF EXISTS platform.idx_pl_district_pincode;
DROP INDEX IF EXISTS platform.idx_pl_business;
DROP INDEX IF EXISTS platform.idx_pl_compliance;
DROP INDEX IF EXISTS platform.idx_pl_tier;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE INDEX IF NOT EXISTS idx_pl_verified_keyset ON platform.platform_leads (verified_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_pl_state_city ON platform.platform_leads (state_geo, city);
CREATE INDEX IF NOT EXISTS idx_pl_district_pincode ON platform.platform_leads (district, pincode);
CREATE INDEX IF NOT EXISTS idx_pl_business ON platform.platform_leads (business_type, medicine_system, order_value, buy_timeline);
CREATE INDEX IF NOT EXISTS idx_pl_compliance ON platform.platform_leads (has_drug_licence, has_gst, gst_verified);
CREATE INDEX IF NOT EXISTS idx_pl_tier ON platform.platform_leads (tier);
ALTER TABLE platform.platform_leads DROP COLUMN IF EXISTS masked_pincode, DROP COLUMN IF EXISTS masked_name;
-- +goose StatementEnd
