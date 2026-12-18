-- Platform module — UnverifiedContact queries. Per ADR 0059.

-- name: InsertUnverifiedContact :exec
INSERT INTO platform.unverified_contacts (
    id, state, rejection_reason, rejection_reason_code,
    busy_callback_at, busy_callback_end_at, platform_lead_id,
    contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
    has_drug_licence, has_gst, gst_number, has_pan, pan_number,
    business_type, medicine_system, product_ranges, dosage_forms,
    order_value, buy_timeline,
    created_at, created_by_membership_id,
    verified_at, verified_by_membership_id,
    rejected_at, rejected_by_membership_id, upload_id
) VALUES (
    $1, $2, $3, $32,
    $4, $5, $6,
    $7, $8, $9, $10, $11, $12, $13, $14,
    $15, $16, $17, $18, $19,
    $20, $21, $22, $23,
    $24, $25,
    $26, $27,
    $28, $29,
    $30, $31, $33
);

-- name: UpdateUnverifiedContact :exec
UPDATE platform.unverified_contacts SET
    state                     = $2,
    rejection_reason          = $3,
    rejection_reason_code     = $30,
    busy_callback_at          = $4,
    busy_callback_end_at      = $5,
    platform_lead_id          = $6,
    verified_at               = $7,
    verified_by_membership_id = $8,
    rejected_at               = $9,
    rejected_by_membership_id = $10,
    contact_name = $11, mobile_e164 = $12, email = $13, pincode = $14, city = $15, district = $16, state_geo = $17, street = $18,
    has_drug_licence = $19, has_gst = $20, gst_number = $21, has_pan = $22, pan_number = $23,
    business_type = $24, medicine_system = $25, product_ranges = $26, dosage_forms = $27,
    order_value = $28, buy_timeline = $29
WHERE id = $1;

-- name: GetUnverifiedContactByID :one
SELECT id, state, rejection_reason,
       busy_callback_at, busy_callback_end_at, platform_lead_id,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       created_at, created_by_membership_id,
       verified_at, verified_by_membership_id,
       rejected_at, rejected_by_membership_id,
       contact_name_key, city_key, rejection_reason_code, upload_id
FROM   platform.unverified_contacts
WHERE  id = $1;


-- name: ListContactsByIDs :many
-- The contacts of a page of the list, by id (the walks answer keys; the rows are read for the page only). The order is the caller's.
SELECT id, state, rejection_reason,
       busy_callback_at, busy_callback_end_at, platform_lead_id,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       created_at, created_by_membership_id,
       verified_at, verified_by_membership_id,
       rejected_at, rejected_by_membership_id,
       contact_name_key, city_key, rejection_reason_code, upload_id
FROM   platform.unverified_contacts
WHERE  id = ANY(sqlc.arg(ids)::uuid[]);

-- name: ListContactCallsNewest :many
SELECT id, contact_id, outcome_code, notes, callback_window_start_at, callback_window_end_at, logged_at, logged_by_membership_id, consent_given
FROM   platform.verification_calls
WHERE  contact_id = sqlc.arg(contact_id)::uuid
AND    (logged_at, id) < (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY logged_at DESC, id DESC
LIMIT  sqlc.arg(page_size);

-- name: ListContactCallsOldest :many
SELECT id, contact_id, outcome_code, notes, callback_window_start_at, callback_window_end_at, logged_at, logged_by_membership_id, consent_given
FROM   platform.verification_calls
WHERE  contact_id = sqlc.arg(contact_id)::uuid
AND    (logged_at, id) > (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY logged_at ASC, id ASC
LIMIT  sqlc.arg(page_size);

-- name: CountContactCalls :one
SELECT count(*) FROM platform.verification_calls WHERE contact_id = sqlc.arg(contact_id)::uuid;

-- name: ListMobileHolders :many
-- Everything that holds this contact's mobile number besides the contact itself: other contacts (any state) and leads, oldest first, at most
-- max_rows (the caller asks one more than it shows, to know there are more).
SELECT 'contact'::text AS kind, id, state, created_at AS at
FROM   platform.unverified_contacts
WHERE  mobile_e164 = sqlc.arg(mobile)::text AND id <> sqlc.arg(except_id)::uuid
UNION ALL
SELECT 'lead'::text, id, listing_state, created_at
FROM   platform.platform_leads
WHERE  mobile_e164 = sqlc.arg(mobile)::text AND source_contact_id <> sqlc.arg(except_id)::uuid
ORDER  BY at, id
LIMIT  sqlc.arg(max_rows)::int;

-- name: LockMobile :exec
-- Serialises every writer of one mobile number until its transaction ends, so the holder check and the write are one step.
SELECT pg_advisory_xact_lock(hashtextextended('platform.mobile:' || sqlc.arg(mobile)::text, 0));

-- name: FindLiveContactByMobile :many
-- A live contact (new, in call, busy or verified: spec call 12) with this mobile number, other than the one given (the nil uuid for
-- none). A verified contact comes last: its lead, when there is one, is the better answer.
SELECT id, state, created_at
FROM   platform.unverified_contacts
WHERE  mobile_e164 = sqlc.arg(mobile)::text
  AND  state IN ('new', 'in_call', 'busy', 'verified')
  AND  id <> sqlc.arg(except_id)::uuid
ORDER  BY (state = 'verified'), created_at, id
LIMIT  1;

-- name: FindRejectedContactByMobile :many
SELECT id
FROM   platform.unverified_contacts
WHERE  mobile_e164 = sqlc.arg(mobile)::text
  AND  state = 'rejected'
  AND  id <> sqlc.arg(except_id)::uuid
LIMIT  1;

-- name: FindLeadByMobile :many
-- A marketplace lead with this mobile number, other than the one the contact became.
SELECT id, listing_state, created_at
FROM   platform.platform_leads
WHERE  mobile_e164 = sqlc.arg(mobile)::text
  AND  source_contact_id <> sqlc.arg(except_id)::uuid
ORDER  BY created_at, id
LIMIT  1;

-- name: GetUnverifiedContactByIDForUpdate :one
-- Row-locks the contact for a write: two writers of one contact queue here, so each decides (compares and claims a mobile
-- number, applies a transition) on what the other left, never on a copy the other has made stale.
SELECT id, state, rejection_reason,
       busy_callback_at, busy_callback_end_at, platform_lead_id,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       created_at, created_by_membership_id,
       verified_at, verified_by_membership_id,
       rejected_at, rejected_by_membership_id,
       contact_name_key, city_key, rejection_reason_code, upload_id
FROM   platform.unverified_contacts
WHERE  id = $1
FOR UPDATE;

-- The supply console's list of contacts, under the LIST SCAN BUDGET (the rule of every list). A list read is a walk of ONE ordered index
-- from the keyset, and every filter that index does not serve is a residual evaluated on the row the walk reads (the `matched` flag), never a
-- condition of the seek: a seek that kept a second filter in its WHERE would have the index serve one and read past rows for the other, and
-- the budget would count rows that had passed, not rows read. The reader (the Go side of this file) chooses the walk: a mobile number
-- walks idx_uvc_mobile_created, else a city idx_uvc_city_created, else a geo state idx_uvc_state_geo_created, else a state
-- idx_uvc_<state>_created (its partial index, one walk per state), else idx_uvc_created; the callback queue walks idx_uvc_callback (the busy
-- contacts with a callback; callback_due is a range of that index); a name search walks idx_uvc_name_key on the prefix range, in name order.
-- The selector `walk` is folded away by the custom plan.
--
-- The walk is a recursive LIMIT 1 seek per step (the four statements below are generated: contactsqlgen): each step reads the next index
-- key after the previous one (the cursor sits behind OFFSET 0, so one plan serves every bound), evaluates the residuals on that row, and a
-- step counter, which is the number of index entries read, ends the walk at scan_budget + 1 steps (the look-ahead step says the index goes on;
-- its row is neither returned nor part of the cursor) or, once a page of rows has matched, at page_size matches; with no residual filter every
-- row matches, so it stops at the page (has_residual false). The plan is the same whatever the statistics or the visibility map say, and
-- no Sort holds a read. A statement answers its matching rows and the row the walk stopped at, flagged is_last, with `scanned`, the steps
-- it took, and `n`, each row's step (the rows come back unordered: the reader puts them in step order). A walk that took more than
-- scan_budget steps stopped short of the end of the index, and the reader then answers a short (even empty) page with more=true and a
-- cursor on the last key SCANNED, not the last returned. A step reads the INCLUDE columns of its index only, so it is an index-only seek; the
-- rows of the page are then read from the table by id (ListContactsByIDs). The entries of rows updated since the last VACUUM are dead
-- beside their live ones until autovacuum clears them (the production checklist); the budget counts live steps.

-- BEGIN generated by internal/platform/adapters/contactsqlgen (go generate ./internal/platform/adapters, then go tool sqlc generate)
-- name: ListContactsOldest :many
-- created_at, oldest first (the default: the queue is worked from its oldest).
WITH RECURSIVE walk AS (
    SELECT x.id, x.state, x.state_geo, x.city_key, x.contact_name_key, x.created_at, x.busy_callback_at, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_time)::timestamptz AS created_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((sqlc.narg(states)::text[] IS NULL OR s.state = ANY(sqlc.narg(states)::text[]))
            AND (sqlc.narg(state_geo)::text IS NULL OR s.state_geo = sqlc.narg(state_geo)::text)
            AND (sqlc.narg(city)::text IS NULL OR s.city_key = sqlc.narg(city)::text)
            AND (NOT sqlc.arg(callback_due)::boolean OR (s.state = 'busy' AND s.busy_callback_at <= sqlc.arg(now_at)::timestamptz))
            AND (sqlc.narg(q_name)::text IS NULL
                 OR (s.contact_name_key >= lower(sqlc.narg(q_name)::text) AND s.contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))), false)::boolean AS matched
             FROM (
                 SELECT id, state, state_geo, city_key, contact_name_key, created_at, busy_callback_at
                 FROM   platform.unverified_contacts
                 WHERE  (sqlc.arg(walk)::text <> 'state' OR state = sqlc.narg(walk_state)::text)
             AND    (sqlc.arg(walk)::text <> 'state_geo' OR state_geo = sqlc.narg(state_geo)::text)
             AND    (sqlc.arg(walk)::text <> 'city' OR city_key = sqlc.narg(city)::text)
             AND    (sqlc.arg(walk)::text <> 'mobile' OR mobile_e164 = sqlc.narg(mobile)::text)
             AND    (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
             AND    (sqlc.narg(to_at)::timestamptz IS NULL OR created_at < sqlc.narg(to_at)::timestamptz)
                 AND    (created_at, id) > (c.created_at, c.id)
                 ORDER  BY created_at ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.state, x.state_geo, x.city_key, x.contact_name_key, x.created_at, x.busy_callback_at, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((sqlc.narg(states)::text[] IS NULL OR s.state = ANY(sqlc.narg(states)::text[]))
            AND (sqlc.narg(state_geo)::text IS NULL OR s.state_geo = sqlc.narg(state_geo)::text)
            AND (sqlc.narg(city)::text IS NULL OR s.city_key = sqlc.narg(city)::text)
            AND (NOT sqlc.arg(callback_due)::boolean OR (s.state = 'busy' AND s.busy_callback_at <= sqlc.arg(now_at)::timestamptz))
            AND (sqlc.narg(q_name)::text IS NULL
                 OR (s.contact_name_key >= lower(sqlc.narg(q_name)::text) AND s.contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))), false)::boolean AS matched
             FROM (
                 SELECT id, state, state_geo, city_key, contact_name_key, created_at, busy_callback_at
                 FROM   platform.unverified_contacts
                 WHERE  (sqlc.arg(walk)::text <> 'state' OR state = sqlc.narg(walk_state)::text)
             AND    (sqlc.arg(walk)::text <> 'state_geo' OR state_geo = sqlc.narg(state_geo)::text)
             AND    (sqlc.arg(walk)::text <> 'city' OR city_key = sqlc.narg(city)::text)
             AND    (sqlc.arg(walk)::text <> 'mobile' OR mobile_e164 = sqlc.narg(mobile)::text)
             AND    (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
             AND    (sqlc.narg(to_at)::timestamptz IS NULL OR created_at < sqlc.narg(to_at)::timestamptz)
                 AND    (created_at, id) > (w.created_at, w.id)
                 ORDER  BY created_at ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.state, t.state_geo, t.city_key, t.contact_name_key, t.created_at, t.busy_callback_at,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: ListContactsNewest :many
-- created_at, newest first.
WITH RECURSIVE walk AS (
    SELECT x.id, x.state, x.state_geo, x.city_key, x.contact_name_key, x.created_at, x.busy_callback_at, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_time)::timestamptz AS created_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((sqlc.narg(states)::text[] IS NULL OR s.state = ANY(sqlc.narg(states)::text[]))
            AND (sqlc.narg(state_geo)::text IS NULL OR s.state_geo = sqlc.narg(state_geo)::text)
            AND (sqlc.narg(city)::text IS NULL OR s.city_key = sqlc.narg(city)::text)
            AND (NOT sqlc.arg(callback_due)::boolean OR (s.state = 'busy' AND s.busy_callback_at <= sqlc.arg(now_at)::timestamptz))
            AND (sqlc.narg(q_name)::text IS NULL
                 OR (s.contact_name_key >= lower(sqlc.narg(q_name)::text) AND s.contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))), false)::boolean AS matched
             FROM (
                 SELECT id, state, state_geo, city_key, contact_name_key, created_at, busy_callback_at
                 FROM   platform.unverified_contacts
                 WHERE  (sqlc.arg(walk)::text <> 'state' OR state = sqlc.narg(walk_state)::text)
             AND    (sqlc.arg(walk)::text <> 'state_geo' OR state_geo = sqlc.narg(state_geo)::text)
             AND    (sqlc.arg(walk)::text <> 'city' OR city_key = sqlc.narg(city)::text)
             AND    (sqlc.arg(walk)::text <> 'mobile' OR mobile_e164 = sqlc.narg(mobile)::text)
             AND    (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
             AND    (sqlc.narg(to_at)::timestamptz IS NULL OR created_at < sqlc.narg(to_at)::timestamptz)
                 AND    (created_at, id) < (c.created_at, c.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.state, x.state_geo, x.city_key, x.contact_name_key, x.created_at, x.busy_callback_at, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((sqlc.narg(states)::text[] IS NULL OR s.state = ANY(sqlc.narg(states)::text[]))
            AND (sqlc.narg(state_geo)::text IS NULL OR s.state_geo = sqlc.narg(state_geo)::text)
            AND (sqlc.narg(city)::text IS NULL OR s.city_key = sqlc.narg(city)::text)
            AND (NOT sqlc.arg(callback_due)::boolean OR (s.state = 'busy' AND s.busy_callback_at <= sqlc.arg(now_at)::timestamptz))
            AND (sqlc.narg(q_name)::text IS NULL
                 OR (s.contact_name_key >= lower(sqlc.narg(q_name)::text) AND s.contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))), false)::boolean AS matched
             FROM (
                 SELECT id, state, state_geo, city_key, contact_name_key, created_at, busy_callback_at
                 FROM   platform.unverified_contacts
                 WHERE  (sqlc.arg(walk)::text <> 'state' OR state = sqlc.narg(walk_state)::text)
             AND    (sqlc.arg(walk)::text <> 'state_geo' OR state_geo = sqlc.narg(state_geo)::text)
             AND    (sqlc.arg(walk)::text <> 'city' OR city_key = sqlc.narg(city)::text)
             AND    (sqlc.arg(walk)::text <> 'mobile' OR mobile_e164 = sqlc.narg(mobile)::text)
             AND    (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
             AND    (sqlc.narg(to_at)::timestamptz IS NULL OR created_at < sqlc.narg(to_at)::timestamptz)
                 AND    (created_at, id) < (w.created_at, w.id)
                 ORDER  BY created_at DESC, id DESC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.state, t.state_geo, t.city_key, t.contact_name_key, t.created_at, t.busy_callback_at,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: ListContactsByCallback :many
-- callback_at, the soonest callback first: the busy contacts only (a contact with no callback has no place in this order).
WITH RECURSIVE walk AS (
    SELECT x.id, x.state, x.state_geo, x.city_key, x.contact_name_key, x.created_at, x.busy_callback_at, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_time)::timestamptz AS busy_callback_at, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((sqlc.narg(states)::text[] IS NULL OR s.state = ANY(sqlc.narg(states)::text[]))
            AND (sqlc.narg(state_geo)::text IS NULL OR s.state_geo = sqlc.narg(state_geo)::text)
            AND (sqlc.narg(city)::text IS NULL OR s.city_key = sqlc.narg(city)::text)
            AND (sqlc.narg(from_at)::timestamptz IS NULL OR s.created_at >= sqlc.narg(from_at)::timestamptz)
            AND (sqlc.narg(to_at)::timestamptz IS NULL OR s.created_at < sqlc.narg(to_at)::timestamptz)
            AND (sqlc.narg(q_name)::text IS NULL
                 OR (s.contact_name_key >= lower(sqlc.narg(q_name)::text) AND s.contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))), false)::boolean AS matched
             FROM (
                 SELECT id, state, state_geo, city_key, contact_name_key, created_at, busy_callback_at
                 FROM   platform.unverified_contacts
                 WHERE  state = 'busy' AND busy_callback_at IS NOT NULL
             AND    (NOT sqlc.arg(callback_due)::boolean OR busy_callback_at <= sqlc.arg(now_at)::timestamptz)
                 AND    (busy_callback_at, id) > (c.busy_callback_at, c.id)
                 ORDER  BY busy_callback_at ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.state, x.state_geo, x.city_key, x.contact_name_key, x.created_at, x.busy_callback_at, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((sqlc.narg(states)::text[] IS NULL OR s.state = ANY(sqlc.narg(states)::text[]))
            AND (sqlc.narg(state_geo)::text IS NULL OR s.state_geo = sqlc.narg(state_geo)::text)
            AND (sqlc.narg(city)::text IS NULL OR s.city_key = sqlc.narg(city)::text)
            AND (sqlc.narg(from_at)::timestamptz IS NULL OR s.created_at >= sqlc.narg(from_at)::timestamptz)
            AND (sqlc.narg(to_at)::timestamptz IS NULL OR s.created_at < sqlc.narg(to_at)::timestamptz)
            AND (sqlc.narg(q_name)::text IS NULL
                 OR (s.contact_name_key >= lower(sqlc.narg(q_name)::text) AND s.contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))), false)::boolean AS matched
             FROM (
                 SELECT id, state, state_geo, city_key, contact_name_key, created_at, busy_callback_at
                 FROM   platform.unverified_contacts
                 WHERE  state = 'busy' AND busy_callback_at IS NOT NULL
             AND    (NOT sqlc.arg(callback_due)::boolean OR busy_callback_at <= sqlc.arg(now_at)::timestamptz)
                 AND    (busy_callback_at, id) > (w.busy_callback_at, w.id)
                 ORDER  BY busy_callback_at ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.state, t.state_geo, t.city_key, t.contact_name_key, t.created_at, t.busy_callback_at,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));

-- name: ListContactsByName :many
-- contact name, A to Z: the contacts whose name starts with q_name, in name order (the sort of a name search, walked on its prefix range).
WITH RECURSIVE walk AS (
    SELECT x.id, x.state, x.state_geo, x.city_key, x.contact_name_key, x.created_at, x.busy_callback_at, x.matched, 1 AS n, x.matched::int AS m
    FROM   (SELECT sqlc.arg(cursor_text)::text AS contact_name_key, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((sqlc.narg(states)::text[] IS NULL OR s.state = ANY(sqlc.narg(states)::text[]))
            AND (sqlc.narg(state_geo)::text IS NULL OR s.state_geo = sqlc.narg(state_geo)::text)
            AND (sqlc.narg(city)::text IS NULL OR s.city_key = sqlc.narg(city)::text)
            AND (sqlc.narg(from_at)::timestamptz IS NULL OR s.created_at >= sqlc.narg(from_at)::timestamptz)
            AND (sqlc.narg(to_at)::timestamptz IS NULL OR s.created_at < sqlc.narg(to_at)::timestamptz)
            AND (NOT sqlc.arg(callback_due)::boolean OR (s.state = 'busy' AND s.busy_callback_at <= sqlc.arg(now_at)::timestamptz))), false)::boolean AS matched
             FROM (
                 SELECT id, state, state_geo, city_key, contact_name_key, created_at, busy_callback_at
                 FROM   platform.unverified_contacts
                 WHERE  contact_name_key >= lower(sqlc.arg(q_name)::text) AND contact_name_key < lower(sqlc.arg(q_name)::text) || chr(1114111)
                 AND    (contact_name_key, id) > (c.contact_name_key, c.id)
                 ORDER  BY contact_name_key ASC, id ASC
                 LIMIT  1) s) x
    UNION ALL
    SELECT x.id, x.state, x.state_geo, x.city_key, x.contact_name_key, x.created_at, x.busy_callback_at, x.matched, w.n + 1, w.m + x.matched::int
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT s.*, COALESCE(((sqlc.narg(states)::text[] IS NULL OR s.state = ANY(sqlc.narg(states)::text[]))
            AND (sqlc.narg(state_geo)::text IS NULL OR s.state_geo = sqlc.narg(state_geo)::text)
            AND (sqlc.narg(city)::text IS NULL OR s.city_key = sqlc.narg(city)::text)
            AND (sqlc.narg(from_at)::timestamptz IS NULL OR s.created_at >= sqlc.narg(from_at)::timestamptz)
            AND (sqlc.narg(to_at)::timestamptz IS NULL OR s.created_at < sqlc.narg(to_at)::timestamptz)
            AND (NOT sqlc.arg(callback_due)::boolean OR (s.state = 'busy' AND s.busy_callback_at <= sqlc.arg(now_at)::timestamptz))), false)::boolean AS matched
             FROM (
                 SELECT id, state, state_geo, city_key, contact_name_key, created_at, busy_callback_at
                 FROM   platform.unverified_contacts
                 WHERE  contact_name_key >= lower(sqlc.arg(q_name)::text) AND contact_name_key < lower(sqlc.arg(q_name)::text) || chr(1114111)
                 AND    (contact_name_key, id) > (w.contact_name_key, w.id)
                 ORDER  BY contact_name_key ASC, id ASC
                 LIMIT  1) s) x
    WHERE  w.n < CASE WHEN sqlc.arg(has_residual)::boolean THEN sqlc.arg(scan_budget)::int + 1 ELSE sqlc.arg(page_size)::int END
    AND    w.m < sqlc.arg(page_size)::int
)
SELECT t.id, t.state, t.state_geo, t.city_key, t.contact_name_key, t.created_at, t.busy_callback_at,
       t.matched, (t.n = LEAST(t.total, sqlc.arg(scan_budget)::int)) AS is_last, t.total AS scanned, t.n
FROM (SELECT w.*, (count(*) OVER ())::bigint AS total FROM walk w) t
WHERE  t.n <= sqlc.arg(scan_budget)::int AND (t.matched OR t.n = LEAST(t.total, sqlc.arg(scan_budget)::int));
-- END generated
