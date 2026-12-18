-- Platform module — UnverifiedContact queries. Per ADR 0059.

-- name: InsertUnverifiedContact :exec
INSERT INTO platform.unverified_contacts (
    id, state, rejection_reason,
    busy_callback_at, busy_callback_end_at, platform_lead_id,
    contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
    has_drug_licence, has_gst, gst_number, has_pan, pan_number,
    business_type, medicine_system, product_ranges, dosage_forms,
    order_value, buy_timeline,
    created_at, created_by_membership_id,
    verified_at, verified_by_membership_id,
    rejected_at, rejected_by_membership_id
) VALUES (
    $1, $2, $3,
    $4, $5, $6,
    $7, $8, $9, $10, $11, $12, $13, $14,
    $15, $16, $17, $18, $19,
    $20, $21, $22, $23,
    $24, $25,
    $26, $27,
    $28, $29,
    $30, $31
);

-- name: UpdateUnverifiedContact :exec
UPDATE platform.unverified_contacts SET
    state                     = $2,
    rejection_reason          = $3,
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
       contact_name_key, city_key
FROM   platform.unverified_contacts
WHERE  id = $1;


-- The supply console's list of contacts, under the LIST SCAN BUDGET (the rule of every list): one statement per offered sort walks
-- its ordered index (idx_uvc_created for both created_at sorts, idx_uvc_callback for callback_at, which lists the busy contacts) from
-- the keyset, with the indexable filters (state, geo state, city, created range) as the walk's own conditions, and stops after
-- scan_budget index rows however few of them match (a walk with no residual filter keeps every row it reads, so it stops at the page). The other filters (callback_due, the name prefix) are residuals over that bounded
-- walk. It answers the matching rows, page_size at most, and the last row it scanned, flagged is_last, with `scanned`, the number of
-- rows the walk read: a walk that read scan_budget rows may have stopped short of the end of the index, and the reader then answers a
-- short (even empty) page with more=true and a cursor on that row, so the next page resumes after the last key SCANNED, not the last
-- returned. No Sort holds a table read: the window functions number the bounded walk in its own order.

-- name: ListContactsOldest :many
-- created_at, oldest first (the default: the queue is worked from its oldest).
SELECT t.id, t.state, t.rejection_reason,
       t.busy_callback_at, t.busy_callback_end_at, t.platform_lead_id,
       t.contact_name, t.mobile_e164, t.email, t.pincode, t.city, t.district, t.state_geo, t.street,
       t.has_drug_licence, t.has_gst, t.gst_number, t.has_pan, t.pan_number,
       t.business_type, t.medicine_system, t.product_ranges, t.dosage_forms,
       t.order_value, t.buy_timeline,
       t.created_at, t.created_by_membership_id,
       t.verified_at, t.verified_by_membership_id,
       t.rejected_at, t.rejected_by_membership_id,
       t.contact_name_key, t.city_key,
       t.matched, t.is_last, t.scanned
FROM (
    SELECT s.*,
           COALESCE(((NOT sqlc.arg(callback_due)::boolean OR (s.state = 'busy' AND s.busy_callback_at <= sqlc.arg(now_at)::timestamptz))
            AND (sqlc.narg(q_name)::text IS NULL
                 OR (s.contact_name_key >= lower(sqlc.narg(q_name)::text) AND s.contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))), false)::boolean AS matched,
           (s.rn = s.n) AS is_last, s.n AS scanned
    FROM (
        SELECT c.*, row_number() OVER w AS rn, count(*) OVER w AS n
        FROM (
            SELECT id, state, rejection_reason,
       busy_callback_at, busy_callback_end_at, platform_lead_id,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       created_at, created_by_membership_id,
       verified_at, verified_by_membership_id,
       rejected_at, rejected_by_membership_id,
       contact_name_key, city_key
            FROM   platform.unverified_contacts
            WHERE  (sqlc.narg(state)::text IS NULL OR state = sqlc.narg(state)::text)
            AND    (sqlc.narg(state_geo)::text IS NULL OR state_geo = sqlc.narg(state_geo)::text)
            AND    (sqlc.narg(city)::text IS NULL OR city_key = sqlc.narg(city)::text)
            AND    (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
            AND    (sqlc.narg(to_at)::timestamptz IS NULL OR created_at < sqlc.narg(to_at)::timestamptz)
            AND    (created_at, id) > (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
            ORDER  BY created_at ASC, id ASC
            LIMIT  CASE WHEN sqlc.narg(q_name)::text IS NULL AND NOT sqlc.arg(callback_due)::boolean THEN sqlc.arg(page_size)::int ELSE sqlc.arg(scan_budget)::int END
        ) c
        WINDOW w AS (ORDER BY c.created_at ASC, c.id ASC ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)
    ) s
) t
WHERE  t.matched OR t.is_last
ORDER  BY t.created_at ASC, t.id ASC
LIMIT  sqlc.arg(page_size);

-- name: ListContactsNewest :many
-- created_at, newest first.
SELECT t.id, t.state, t.rejection_reason,
       t.busy_callback_at, t.busy_callback_end_at, t.platform_lead_id,
       t.contact_name, t.mobile_e164, t.email, t.pincode, t.city, t.district, t.state_geo, t.street,
       t.has_drug_licence, t.has_gst, t.gst_number, t.has_pan, t.pan_number,
       t.business_type, t.medicine_system, t.product_ranges, t.dosage_forms,
       t.order_value, t.buy_timeline,
       t.created_at, t.created_by_membership_id,
       t.verified_at, t.verified_by_membership_id,
       t.rejected_at, t.rejected_by_membership_id,
       t.contact_name_key, t.city_key,
       t.matched, t.is_last, t.scanned
FROM (
    SELECT s.*,
           COALESCE(((NOT sqlc.arg(callback_due)::boolean OR (s.state = 'busy' AND s.busy_callback_at <= sqlc.arg(now_at)::timestamptz))
            AND (sqlc.narg(q_name)::text IS NULL
                 OR (s.contact_name_key >= lower(sqlc.narg(q_name)::text) AND s.contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))), false)::boolean AS matched,
           (s.rn = s.n) AS is_last, s.n AS scanned
    FROM (
        SELECT c.*, row_number() OVER w AS rn, count(*) OVER w AS n
        FROM (
            SELECT id, state, rejection_reason,
       busy_callback_at, busy_callback_end_at, platform_lead_id,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       created_at, created_by_membership_id,
       verified_at, verified_by_membership_id,
       rejected_at, rejected_by_membership_id,
       contact_name_key, city_key
            FROM   platform.unverified_contacts
            WHERE  (sqlc.narg(state)::text IS NULL OR state = sqlc.narg(state)::text)
            AND    (sqlc.narg(state_geo)::text IS NULL OR state_geo = sqlc.narg(state_geo)::text)
            AND    (sqlc.narg(city)::text IS NULL OR city_key = sqlc.narg(city)::text)
            AND    (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
            AND    (sqlc.narg(to_at)::timestamptz IS NULL OR created_at < sqlc.narg(to_at)::timestamptz)
            AND    (created_at, id) < (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
            ORDER  BY created_at DESC, id DESC
            LIMIT  CASE WHEN sqlc.narg(q_name)::text IS NULL AND NOT sqlc.arg(callback_due)::boolean THEN sqlc.arg(page_size)::int ELSE sqlc.arg(scan_budget)::int END
        ) c
        WINDOW w AS (ORDER BY c.created_at DESC, c.id DESC ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)
    ) s
) t
WHERE  t.matched OR t.is_last
ORDER  BY t.created_at DESC, t.id DESC
LIMIT  sqlc.arg(page_size);

-- name: ListContactsByCallback :many
-- callback_at, the soonest callback first: the busy contacts only (a contact with no callback has no place in this order).
SELECT t.id, t.state, t.rejection_reason,
       t.busy_callback_at, t.busy_callback_end_at, t.platform_lead_id,
       t.contact_name, t.mobile_e164, t.email, t.pincode, t.city, t.district, t.state_geo, t.street,
       t.has_drug_licence, t.has_gst, t.gst_number, t.has_pan, t.pan_number,
       t.business_type, t.medicine_system, t.product_ranges, t.dosage_forms,
       t.order_value, t.buy_timeline,
       t.created_at, t.created_by_membership_id,
       t.verified_at, t.verified_by_membership_id,
       t.rejected_at, t.rejected_by_membership_id,
       t.contact_name_key, t.city_key,
       t.matched, t.is_last, t.scanned
FROM (
    SELECT s.*,
           COALESCE(((NOT sqlc.arg(callback_due)::boolean OR (s.state = 'busy' AND s.busy_callback_at <= sqlc.arg(now_at)::timestamptz))
            AND (sqlc.narg(q_name)::text IS NULL
                 OR (s.contact_name_key >= lower(sqlc.narg(q_name)::text) AND s.contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))), false)::boolean AS matched,
           (s.rn = s.n) AS is_last, s.n AS scanned
    FROM (
        SELECT c.*, row_number() OVER w AS rn, count(*) OVER w AS n
        FROM (
            SELECT id, state, rejection_reason,
       busy_callback_at, busy_callback_end_at, platform_lead_id,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       created_at, created_by_membership_id,
       verified_at, verified_by_membership_id,
       rejected_at, rejected_by_membership_id,
       contact_name_key, city_key
            FROM   platform.unverified_contacts
            WHERE  (sqlc.narg(state)::text IS NULL OR state = sqlc.narg(state)::text)
            AND    (state = 'busy' AND busy_callback_at IS NOT NULL AND (NOT sqlc.arg(callback_due)::boolean OR busy_callback_at <= sqlc.arg(now_at)::timestamptz))
            AND    (sqlc.narg(state_geo)::text IS NULL OR state_geo = sqlc.narg(state_geo)::text)
            AND    (sqlc.narg(city)::text IS NULL OR city_key = sqlc.narg(city)::text)
            AND    (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
            AND    (sqlc.narg(to_at)::timestamptz IS NULL OR created_at < sqlc.narg(to_at)::timestamptz)
            AND    (busy_callback_at, id) > (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
            ORDER  BY busy_callback_at ASC, id ASC
            LIMIT  CASE WHEN sqlc.narg(q_name)::text IS NULL THEN sqlc.arg(page_size)::int ELSE sqlc.arg(scan_budget)::int END
        ) c
        WINDOW w AS (ORDER BY c.busy_callback_at ASC, c.id ASC ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)
    ) s
) t
WHERE  t.matched OR t.is_last
ORDER  BY t.busy_callback_at ASC, t.id ASC
LIMIT  sqlc.arg(page_size);

-- name: ListContactsByMobile :many
-- The contacts that hold one mobile number: the live one and the closed twins before it, a handful. The holders are read through the
-- number's index under a LIMIT (mobile_scan_cap), then ordered and paged: the Sort sees at most that many rows, never the table.
-- The same residual filters apply; the reader applies the state filter to these few rows.
SELECT c.id, c.state, c.rejection_reason,
       c.busy_callback_at, c.busy_callback_end_at, c.platform_lead_id,
       c.contact_name, c.mobile_e164, c.email, c.pincode, c.city, c.district, c.state_geo, c.street,
       c.has_drug_licence, c.has_gst, c.gst_number, c.has_pan, c.pan_number,
       c.business_type, c.medicine_system, c.product_ranges, c.dosage_forms,
       c.order_value, c.buy_timeline,
       c.created_at, c.created_by_membership_id,
       c.verified_at, c.verified_by_membership_id,
       c.rejected_at, c.rejected_by_membership_id,
       c.contact_name_key, c.city_key
FROM (
    SELECT id, state, rejection_reason,
       busy_callback_at, busy_callback_end_at, platform_lead_id,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       created_at, created_by_membership_id,
       verified_at, verified_by_membership_id,
       rejected_at, rejected_by_membership_id,
       contact_name_key, city_key
    FROM   platform.unverified_contacts
    WHERE  mobile_e164 = sqlc.arg(mobile)::text
    LIMIT  sqlc.arg(mobile_scan_cap)
) c
WHERE  (NOT sqlc.arg(callback_due)::boolean OR (c.state = 'busy' AND c.busy_callback_at <= sqlc.arg(now_at)::timestamptz))
AND    (sqlc.narg(state_geo)::text IS NULL OR c.state_geo = sqlc.narg(state_geo)::text)
AND    (sqlc.narg(city)::text IS NULL OR c.city_key = sqlc.narg(city)::text)
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR c.created_at >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR c.created_at < sqlc.narg(to_at)::timestamptz)
AND    (sqlc.narg(q_name)::text IS NULL
        OR (c.contact_name_key >= lower(sqlc.narg(q_name)::text) AND c.contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))
AND    (c.created_at, c.id) > (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY c.created_at ASC, c.id ASC
LIMIT  sqlc.arg(page_size);

-- name: ListContactCallsNewest :many
SELECT id, contact_id, outcome_code, notes, callback_window_start_at, callback_window_end_at, logged_at, logged_by_membership_id
FROM   platform.verification_calls
WHERE  contact_id = sqlc.arg(contact_id)::uuid
AND    (logged_at, id) < (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY logged_at DESC, id DESC
LIMIT  sqlc.arg(page_size);

-- name: ListContactCallsOldest :many
SELECT id, contact_id, outcome_code, notes, callback_window_start_at, callback_window_end_at, logged_at, logged_by_membership_id
FROM   platform.verification_calls
WHERE  contact_id = sqlc.arg(contact_id)::uuid
AND    (logged_at, id) > (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY logged_at ASC, id ASC
LIMIT  sqlc.arg(page_size);

-- name: CountContactCalls :one
SELECT count(*) FROM platform.verification_calls WHERE contact_id = sqlc.arg(contact_id)::uuid;

-- name: ListMobileHolders :many
-- Everything that holds this contact's mobile number besides the contact itself: other contacts (any state) and leads.
SELECT 'contact'::text AS kind, id, state, created_at AS at
FROM   platform.unverified_contacts
WHERE  mobile_e164 = sqlc.arg(mobile)::text AND id <> sqlc.arg(except_id)::uuid
UNION ALL
SELECT 'lead'::text, id, listing_state, created_at
FROM   platform.platform_leads
WHERE  mobile_e164 = sqlc.arg(mobile)::text AND source_contact_id <> sqlc.arg(except_id)::uuid
ORDER  BY at, id;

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
       contact_name_key, city_key
FROM   platform.unverified_contacts
WHERE  id = $1
FOR UPDATE;
