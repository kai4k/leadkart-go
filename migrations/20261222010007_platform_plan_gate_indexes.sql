-- Plan-gate indexes (marketplace Go part B, fix wave 2). Two lists had a filter whose plan was not one walk of the sort's index:
--
-- 1. Browse sorted by slots left with the exclusive filter. An exclusive lead has one slot, so on the slots index (slots left
--    descending) the exclusive leads sit at the far end and the walk would read every other lead first; the planner took the
--    verified index and Sorted every exclusive lead. idx_pl_open_exclusive_slots holds only the open exclusive leads, in the
--    slots order, so the statement walks it. It is partial, so it is small and costs a write only for an exclusive lead.
-- 2. The supply console's `q` by name, and its city and state filters. It was a LIKE over lower(contact_name) inside the created_at walk: a name that matches
--    nothing read every contact. contact_name_key is the stored, lower-cased name (byte order, as CRM's contact_name_key), and
--    idx_uvc_name_key serves the prefix as a range, so a name that matches nothing reads no row and one that matches reads
--    only its matches. Pre-launch: nothing to backfill, the column is generated.
--
-- Both are gated by the plan gates of internal/platform/adapters (TestBrowseStatements_WalkTheirSortIndex,
-- TestContactListStatements_WalkTheirIndex).
-- +goose Up
-- +goose StatementBegin

CREATE INDEX IF NOT EXISTS idx_pl_open_exclusive_slots
    ON platform.platform_leads ((sale_limit - purchase_count), id)
    WHERE listing_state = 'listed' AND purchase_count < sale_limit AND sale_limit = 1;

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
DROP INDEX IF EXISTS platform.idx_pl_open_exclusive_slots;

-- +goose StatementEnd
