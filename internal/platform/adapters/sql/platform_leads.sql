-- Platform module — PlatformLead queries. Per ADR 0059 + ADR 0065 (multi-buyer).

-- name: InsertPlatformLead :execrows
-- A conflict (the id, or the contact the lead is published from: uq_pl_source_contact) writes nothing and answers 0 rows: the
-- publish of a contact is a replay (platformlead.ErrExists).
INSERT INTO platform.platform_leads (
    id, source_contact_id, tier, sale_limit,
    contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
    has_drug_licence, has_gst, gst_number, gst_verified, has_pan, pan_number,
    business_type, medicine_system, product_ranges, dosage_forms,
    order_value, buy_timeline,
    verified_at, verified_by_membership_id, created_at,
    listing_state, base_price_paisa, price_override_paisa, purchase_count, current_price_paisa,
    order_value_rank, last_verified_at, verified_via, consent_at, consent_asked_by, public_note,
    phone_key, search_tokens, version, masked_name, masked_pincode,
    dnc_version, dnc_on
) VALUES (
    $1, $2, $3, $4,
    $5, $6, $7, $8, $9, $10, $11, $12,
    $13, $14, $15, $16, $17, $18,
    $19, $20, $21, $22,
    $23, $24,
    $25, $26, $27,
    $28, $29, $30, $31, $32,
    $33, $34, $35, $36, $37, $38,
    $39, $40, $41, $42, $43,
    $44, $45
)
ON CONFLICT DO NOTHING;

-- name: UpdatePlatformLeadListing :exec
-- Every mutable column of the lead row: the listing facts, the slots held, the GST check. The version moves with it.
UPDATE platform.platform_leads SET
    tier = $2, sale_limit = $3, gst_verified = $4,
    listing_state = $5, base_price_paisa = $6, price_override_paisa = $7, purchase_count = $8,
    current_price_paisa = $9, last_verified_at = $10, verified_via = $11, consent_at = $12,
    consent_asked_by = $13, public_note = $14, unlisted_reason = $15, search_tokens = $16, version = $17,
    dnc_version = $18, dnc_on = $19
WHERE id = $1;

-- name: GetPlatformLeadByID :one
SELECT id, source_contact_id, tier, sale_limit, listing_state, base_price_paisa, price_override_paisa, purchase_count, current_price_paisa, last_verified_at, verified_via, consent_at, consent_asked_by, public_note, unlisted_reason, version, dnc_version, dnc_on,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, gst_verified, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       verified_at, verified_by_membership_id, created_at
FROM   platform.platform_leads
WHERE  id = $1;

-- name: GetPlatformLeadByIDForUpdate :one
-- Row-locks the lead for the purchase tx so concurrent purchases of the same
-- lead serialise — the sale-limit count check is then race-free (ADR 0065).
SELECT id, source_contact_id, tier, sale_limit, listing_state, base_price_paisa, price_override_paisa, purchase_count, current_price_paisa, last_verified_at, verified_via, consent_at, consent_asked_by, public_note, unlisted_reason, version, dnc_version, dnc_on,
       contact_name, mobile_e164, email, pincode, city, district, state_geo, street,
       has_drug_licence, has_gst, gst_number, gst_verified, has_pan, pan_number,
       business_type, medicine_system, product_ranges, dosage_forms,
       order_value, buy_timeline,
       verified_at, verified_by_membership_id, created_at
FROM   platform.platform_leads
WHERE  id = $1
FOR UPDATE;

-- name: PlatformLeadExists :one
-- Whether the lead a verified contact was given exists yet: the contact is "publishing" until the subscriber writes it.
SELECT EXISTS (SELECT 1 FROM platform.platform_leads WHERE id = $1);
