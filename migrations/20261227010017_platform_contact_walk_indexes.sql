-- The supply console's list is a budgeted walk of ONE index per request (the list scan budget). Each walk reads its index only, never the
-- table: the index carries the columns the residual filters and the cursor read (INCLUDE), so a walk of a thousand rows is an index-only
-- scan, and only the page's rows are read from the table, by id. That is also what keeps the plan a walk: a planner that must visit the
-- heap for every row of a small slice prefers a bitmap scan and a Sort of the slice (up to a few budgets of rows) to an ordered walk; an
-- index-only walk of the order the list asks for is the cheaper plan at every size.
--
-- 1. Every walk index gains the INCLUDE columns it lacks of: state, state_geo, city_key, contact_name_key, busy_callback_at, created_at.
-- 2. The number search walks idx_uvc_mobile_created. A number's closed (rejected) twins may accumulate without limit (a live holder refuses a
--    new contact; a rejected one only warns), so the holders of one number have no cap, and a read capped at fifty could cut the live one off.
--    It replaces idx_uvc_mobile (a prefix of it).
-- 3. A state is one partial index of (created_at, id), the smaller, correlated walk of exactly that state's rows, so a state that holds most of the
--    table is not walked through idx_uvc_created with the state as a filter (which reads 1/share times the budget). They replace
--    idx_uvc_state_created_keyset and cost the same writes (a row is in one of them).
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS platform.idx_uvc_created;
CREATE INDEX idx_uvc_created ON platform.unverified_contacts (created_at, id)
    INCLUDE (state, state_geo, city_key, contact_name_key, busy_callback_at);
DROP INDEX IF EXISTS platform.idx_uvc_callback;
CREATE INDEX idx_uvc_callback ON platform.unverified_contacts (busy_callback_at, id)
    INCLUDE (state, state_geo, city_key, contact_name_key, created_at) WHERE state = 'busy';
DROP INDEX IF EXISTS platform.idx_uvc_name_key;
CREATE INDEX idx_uvc_name_key ON platform.unverified_contacts (contact_name_key, id)
    INCLUDE (state, state_geo, city_key, created_at, busy_callback_at);
DROP INDEX IF EXISTS platform.idx_uvc_city_created;
CREATE INDEX idx_uvc_city_created ON platform.unverified_contacts (city_key, created_at, id)
    INCLUDE (state, state_geo, contact_name_key, busy_callback_at);
DROP INDEX IF EXISTS platform.idx_uvc_state_geo_created;
CREATE INDEX idx_uvc_state_geo_created ON platform.unverified_contacts (state_geo, created_at, id)
    INCLUDE (state, city_key, contact_name_key, busy_callback_at);

CREATE INDEX idx_uvc_mobile_created ON platform.unverified_contacts (mobile_e164, created_at, id)
    INCLUDE (state, state_geo, city_key, contact_name_key, busy_callback_at);
DROP INDEX IF EXISTS platform.idx_uvc_mobile;

CREATE INDEX idx_uvc_new_created      ON platform.unverified_contacts (created_at, id) INCLUDE (state, state_geo, city_key, contact_name_key, busy_callback_at) WHERE state = 'new';
CREATE INDEX idx_uvc_in_call_created  ON platform.unverified_contacts (created_at, id) INCLUDE (state, state_geo, city_key, contact_name_key, busy_callback_at) WHERE state = 'in_call';
CREATE INDEX idx_uvc_busy_created     ON platform.unverified_contacts (created_at, id) INCLUDE (state, state_geo, city_key, contact_name_key, busy_callback_at) WHERE state = 'busy';
CREATE INDEX idx_uvc_verified_created ON platform.unverified_contacts (created_at, id) INCLUDE (state, state_geo, city_key, contact_name_key, busy_callback_at) WHERE state = 'verified';
CREATE INDEX idx_uvc_rejected_created ON platform.unverified_contacts (created_at, id) INCLUDE (state, state_geo, city_key, contact_name_key, busy_callback_at) WHERE state = 'rejected';
DROP INDEX IF EXISTS platform.idx_uvc_state_created_keyset;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_uvc_state_created_keyset ON platform.unverified_contacts (state, created_at DESC, id DESC);
DROP INDEX IF EXISTS platform.idx_uvc_rejected_created;
DROP INDEX IF EXISTS platform.idx_uvc_verified_created;
DROP INDEX IF EXISTS platform.idx_uvc_busy_created;
DROP INDEX IF EXISTS platform.idx_uvc_in_call_created;
DROP INDEX IF EXISTS platform.idx_uvc_new_created;

CREATE INDEX idx_uvc_mobile ON platform.unverified_contacts (mobile_e164);
DROP INDEX IF EXISTS platform.idx_uvc_mobile_created;

DROP INDEX IF EXISTS platform.idx_uvc_state_geo_created;
CREATE INDEX idx_uvc_state_geo_created ON platform.unverified_contacts (state_geo, created_at, id);
DROP INDEX IF EXISTS platform.idx_uvc_city_created;
CREATE INDEX idx_uvc_city_created ON platform.unverified_contacts (city_key, created_at, id);
DROP INDEX IF EXISTS platform.idx_uvc_name_key;
CREATE INDEX idx_uvc_name_key ON platform.unverified_contacts (contact_name_key, id);
DROP INDEX IF EXISTS platform.idx_uvc_callback;
CREATE INDEX idx_uvc_callback ON platform.unverified_contacts (busy_callback_at, id) WHERE state = 'busy';
DROP INDEX IF EXISTS platform.idx_uvc_created;
CREATE INDEX idx_uvc_created ON platform.unverified_contacts (created_at, id);

-- +goose StatementEnd
