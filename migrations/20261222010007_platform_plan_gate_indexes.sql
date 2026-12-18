-- Plan-gate indexes (marketplace Go part B, fix wave 2). Two lists had a filter whose plan was not one walk of the sort's index:
--
-- 1. Browse sorted by slots left with the exclusive filter. An exclusive lead has one slot, so on the slots index (slots left
--    descending) the exclusive leads sit at the far end and the walk would read every other lead first; the planner took the
--    verified index and Sorted every exclusive lead. the stored exclusive_open column and one partial index per sort over it (idx_pl_xopen_*) hold only the open exclusive
--    leads, so the exclusive arm of every browse sort walks its own small index in order. They cost a write only for an exclusive lead.
-- 2. The supply console's `q` by name, and its city and state filters. It was a LIKE over lower(contact_name) inside the created_at walk: a name that matches
--    nothing read every contact. contact_name_key is the stored, lower-cased name (byte order, as CRM's contact_name_key), and
--    idx_uvc_name_key serves the prefix as a range, so a name that matches nothing reads no row and one that matches reads
--    only its matches. Pre-launch: nothing to backfill, the column is generated.
--
-- Both are gated by the plan gates of internal/platform/adapters (TestBrowseStatements_WalkTheirSortIndex,
-- TestContactListStatements_WalkTheirIndex).
-- +goose Up
-- +goose StatementBegin

-- exclusive_open: the lead is listed, has one slot and it is free. The browse's exclusive arm reads this one column, so the planner
-- estimates it from its own statistics (the product of three correlated equalities underestimated it and chose a Sort).
ALTER TABLE platform.platform_leads
    ADD COLUMN IF NOT EXISTS exclusive_open boolean GENERATED ALWAYS AS (listing_state = 'listed' AND sale_limit = 1 AND purchase_count < sale_limit) STORED,
    ADD COLUMN IF NOT EXISTS exclusive_open_ranked boolean GENERATED ALWAYS AS (listing_state = 'listed' AND sale_limit = 1 AND purchase_count < sale_limit) STORED;
-- exclusive_open_ranked holds the same value. The browse sorts that walk a key other than the id read it, and the slots sort (whose
-- order is the id) reads exclusive_open, so the two never compete for each other's arm: with one predicate the planner could take a
-- sort's index for the slots arm, read it whole (the id is not its leading column) and Sort, because on a table whose heap follows
-- the verification time that scan costs less than fetching the rows in id order.
-- One partial index per browse sort for the exclusive arm, each over the sort's own keys. Every open exclusive lead holds one slot, so
-- the slots order is the id order.
CREATE INDEX IF NOT EXISTS idx_pl_xopen_verified    ON platform.platform_leads (last_verified_at DESC, id DESC) WHERE exclusive_open_ranked;
CREATE INDEX IF NOT EXISTS idx_pl_xopen_price       ON platform.platform_leads (current_price_paisa, id) WHERE exclusive_open_ranked;
CREATE INDEX IF NOT EXISTS idx_pl_xopen_slots       ON platform.platform_leads (id) WHERE exclusive_open;
CREATE INDEX IF NOT EXISTS idx_pl_xopen_order_value ON platform.platform_leads (order_value_rank, last_verified_at, id) WHERE exclusive_open_ranked;

ALTER TABLE platform.unverified_contacts
    ADD COLUMN IF NOT EXISTS contact_name_key text COLLATE "C" GENERATED ALWAYS AS (lower(contact_name)) STORED;
CREATE INDEX IF NOT EXISTS idx_uvc_name_key ON platform.unverified_contacts (contact_name_key, id);
-- The console's city and state filters, in the created_at order: equality on the first column, then the sort. A city is compared
-- lower-cased, and the comparison must be a plain column equality: the table is under row-level security, and a user qual that
-- is not leakproof (lower() is not) is never an index condition, so an index on lower(city) is never read. city_key is the
-- stored, lower-cased city, as contact_name_key is the name.
ALTER TABLE platform.unverified_contacts
    ADD COLUMN IF NOT EXISTS city_key text COLLATE "C" GENERATED ALWAYS AS (lower(city)) STORED;
CREATE INDEX IF NOT EXISTS idx_uvc_city_created ON platform.unverified_contacts (city_key, created_at, id);
CREATE INDEX IF NOT EXISTS idx_uvc_state_geo_created ON platform.unverified_contacts (state_geo, created_at, id);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS platform.idx_uvc_state_geo_created;
DROP INDEX IF EXISTS platform.idx_uvc_city_created;
ALTER TABLE platform.unverified_contacts DROP COLUMN IF EXISTS city_key;
DROP INDEX IF EXISTS platform.idx_uvc_name_key;
ALTER TABLE platform.unverified_contacts DROP COLUMN IF EXISTS contact_name_key;
DROP INDEX IF EXISTS platform.idx_pl_xopen_order_value;
DROP INDEX IF EXISTS platform.idx_pl_xopen_slots;
DROP INDEX IF EXISTS platform.idx_pl_xopen_price;
DROP INDEX IF EXISTS platform.idx_pl_xopen_verified;
ALTER TABLE platform.platform_leads DROP COLUMN IF EXISTS exclusive_open_ranked, DROP COLUMN IF EXISTS exclusive_open;

-- +goose StatementEnd
