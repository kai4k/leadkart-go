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
    rejected_at, rejected_by_membership_id,
    do_not_contact, dnc_reason, dnc_set_at, dnc_set_by
) VALUES (
    $1, $2, $3,
    $4, $5, $6,
    $7, $8, $9, $10, $11, $12, $13, $14,
    $15, $16, $17, $18, $19,
    $20, $21, $22, $23,
    $24, $25,
    $26, $27,
    $28, $29,
    $30, $31,
    $32, $33, $34, $35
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
    order_value = $28, buy_timeline = $29,
    do_not_contact = $30, dnc_reason = $31, dnc_set_at = $32, dnc_set_by = $33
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
       do_not_contact, dnc_reason, dnc_set_at, dnc_set_by, contact_name_key, city_key
FROM   platform.unverified_contacts
WHERE  id = $1;


-- The supply console's list of contacts. One statement per offered sort, each bound by a keyset (the first page included) and
-- walking an index (idx_uvc_created for both created_at sorts, idx_uvc_callback for callback_at, which lists the busy
-- contacts); the optional filters are arms folded by a custom plan. A q that reads as a mobile number is an equality on it, any
-- other q is a name prefix: a range over contact_name_key (the stored, lower-cased name, byte order), served by idx_uvc_name_key, so a
-- name that matches nothing reads no row.

-- name: ListContactsOldest :many
-- created_at, oldest first (the default: the queue is worked from its oldest).
SELECT id, state, rejection_reason,
       busy_callback_at, busy_callback_end_at, platform_lead_id,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       created_at, created_by_membership_id,
       verified_at, verified_by_membership_id,
       rejected_at, rejected_by_membership_id,
       do_not_contact, dnc_reason, dnc_set_at, dnc_set_by, contact_name_key, city_key
FROM   platform.unverified_contacts
WHERE  (sqlc.narg(state)::text IS NULL OR state = sqlc.narg(state)::text)
AND    (NOT sqlc.arg(callback_due)::boolean OR (state = 'busy' AND busy_callback_at <= sqlc.arg(now_at)::timestamptz))
AND    (sqlc.narg(state_geo)::text IS NULL OR state_geo = sqlc.narg(state_geo)::text)
AND    (sqlc.narg(city)::text IS NULL OR city_key = sqlc.narg(city)::text)
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR created_at < sqlc.narg(to_at)::timestamptz)
AND    (sqlc.narg(q_mobile)::text IS NULL OR mobile_e164 = sqlc.narg(q_mobile)::text)
AND    (sqlc.narg(q_name)::text IS NULL
        OR (contact_name_key >= lower(sqlc.narg(q_name)::text) AND contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))
AND    (created_at, id) > (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY created_at ASC, id ASC
LIMIT  sqlc.arg(page_size);

-- name: ListContactsNewest :many
-- created_at, newest first.
SELECT id, state, rejection_reason,
       busy_callback_at, busy_callback_end_at, platform_lead_id,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       created_at, created_by_membership_id,
       verified_at, verified_by_membership_id,
       rejected_at, rejected_by_membership_id,
       do_not_contact, dnc_reason, dnc_set_at, dnc_set_by, contact_name_key, city_key
FROM   platform.unverified_contacts
WHERE  (sqlc.narg(state)::text IS NULL OR state = sqlc.narg(state)::text)
AND    (NOT sqlc.arg(callback_due)::boolean OR (state = 'busy' AND busy_callback_at <= sqlc.arg(now_at)::timestamptz))
AND    (sqlc.narg(state_geo)::text IS NULL OR state_geo = sqlc.narg(state_geo)::text)
AND    (sqlc.narg(city)::text IS NULL OR city_key = sqlc.narg(city)::text)
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR created_at < sqlc.narg(to_at)::timestamptz)
AND    (sqlc.narg(q_mobile)::text IS NULL OR mobile_e164 = sqlc.narg(q_mobile)::text)
AND    (sqlc.narg(q_name)::text IS NULL
        OR (contact_name_key >= lower(sqlc.narg(q_name)::text) AND contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))
AND    (created_at, id) < (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg(page_size);

-- name: ListContactsByCallback :many
-- callback_at, the soonest callback first: the busy contacts only (a contact with no callback has no place in this order).
SELECT id, state, rejection_reason,
       busy_callback_at, busy_callback_end_at, platform_lead_id,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       created_at, created_by_membership_id,
       verified_at, verified_by_membership_id,
       rejected_at, rejected_by_membership_id,
       do_not_contact, dnc_reason, dnc_set_at, dnc_set_by, contact_name_key, city_key
FROM   platform.unverified_contacts
WHERE  (sqlc.narg(state)::text IS NULL OR state = sqlc.narg(state)::text)
AND    (NOT sqlc.arg(callback_due)::boolean OR (state = 'busy' AND busy_callback_at <= sqlc.arg(now_at)::timestamptz))
AND    (sqlc.narg(state_geo)::text IS NULL OR state_geo = sqlc.narg(state_geo)::text)
AND    (sqlc.narg(city)::text IS NULL OR city_key = sqlc.narg(city)::text)
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR created_at >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR created_at < sqlc.narg(to_at)::timestamptz)
AND    (sqlc.narg(q_mobile)::text IS NULL OR mobile_e164 = sqlc.narg(q_mobile)::text)
AND    (sqlc.narg(q_name)::text IS NULL
        OR (contact_name_key >= lower(sqlc.narg(q_name)::text) AND contact_name_key < lower(sqlc.narg(q_name)::text) || chr(1114111)))
AND    state = 'busy' AND busy_callback_at IS NOT NULL
AND    (busy_callback_at, id) > (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY busy_callback_at ASC, id ASC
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

-- name: FindDoNotContactByMobile :many
-- A contact of any state that carries the do-not-contact mark and holds this mobile number, other than the one given (the nil
-- uuid for none). The mark is the person's request about their phone, so it follows the number past a rejection; lifting it on
-- the contact that holds it frees the number. Served by idx_uvc_mobile.
SELECT id
FROM   platform.unverified_contacts
WHERE  mobile_e164 = sqlc.arg(mobile)::text
  AND  do_not_contact
  AND  id <> sqlc.arg(except_id)::uuid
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
       do_not_contact, dnc_reason, dnc_set_at, dnc_set_by, contact_name_key, city_key
FROM   platform.unverified_contacts
WHERE  id = $1
FOR UPDATE;
