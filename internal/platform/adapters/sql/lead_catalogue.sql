-- Platform module — the staff's catalogue of every lead (Task 15). Read in the platform's scope: every lead, listed or not, open or
-- sold out, with the facts only staff see (the contact's name, number and address). One statement per offered sort, each walking its
-- own plain index (idx_pl_cat_*) by a keyset; the optional filters are arms folded by a custom plan and are residual tests of the
-- walk, except the listing state of the default sort (idx_pl_cat_state_verified). The availability filter reads the stored slots_left.

-- name: ListCatalogueNewest :many
-- last_verified_at, newest first (the default).
SELECT pl.id, pl.source_contact_id, pl.contact_name, pl.mobile_e164, pl.email, pl.pincode, pl.city, pl.district, pl.state_geo,
       pl.business_type, pl.medicine_system, pl.product_ranges, pl.order_value, pl.buy_timeline, pl.has_drug_licence, pl.has_gst,
       pl.gst_verified, pl.tier, pl.sale_limit, pl.purchase_count, pl.base_price_paisa, pl.price_override_paisa, pl.current_price_paisa,
       pl.listing_state, pl.unlisted_reason, pl.last_verified_at, pl.verified_via, (pl.consent_at IS NOT NULL)::boolean AS consent_recorded,
       pl.public_note, pl.dnc_on
FROM   platform.platform_leads pl
WHERE  (sqlc.narg(listing_state)::text IS NULL OR pl.listing_state = sqlc.narg(listing_state)::text)
AND    (sqlc.narg(open)::boolean IS NULL OR (pl.slots_left > 0) = sqlc.narg(open)::boolean)
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(verified_vias)::text[] IS NULL OR pl.verified_via = ANY(sqlc.narg(verified_vias)::text[]))
AND    (sqlc.narg(gst_verified)::boolean IS NULL OR pl.gst_verified = sqlc.narg(gst_verified)::boolean)
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR pl.last_verified_at >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR pl.last_verified_at < sqlc.narg(to_at)::timestamptz)
AND    (sqlc.narg(q_tokens)::text[] IS NULL
        OR NOT EXISTS (SELECT 1 FROM unnest(sqlc.narg(q_tokens)::text[]) tok
                       WHERE NOT EXISTS (SELECT 1 FROM unnest(pl.search_tokens) t WHERE t LIKE tok || '%')))
AND    (pl.last_verified_at, pl.id) < (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY pl.last_verified_at DESC, pl.id DESC
LIMIT  sqlc.arg(page_size);

-- name: ListCatalogueMostBought :many
-- purchase_count, most bought first.
SELECT pl.id, pl.source_contact_id, pl.contact_name, pl.mobile_e164, pl.email, pl.pincode, pl.city, pl.district, pl.state_geo,
       pl.business_type, pl.medicine_system, pl.product_ranges, pl.order_value, pl.buy_timeline, pl.has_drug_licence, pl.has_gst,
       pl.gst_verified, pl.tier, pl.sale_limit, pl.purchase_count, pl.base_price_paisa, pl.price_override_paisa, pl.current_price_paisa,
       pl.listing_state, pl.unlisted_reason, pl.last_verified_at, pl.verified_via, (pl.consent_at IS NOT NULL)::boolean AS consent_recorded,
       pl.public_note, pl.dnc_on
FROM   platform.platform_leads pl
WHERE  (sqlc.narg(listing_state)::text IS NULL OR pl.listing_state = sqlc.narg(listing_state)::text)
AND    (sqlc.narg(open)::boolean IS NULL OR (pl.slots_left + 0 > 0) = sqlc.narg(open)::boolean)
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(verified_vias)::text[] IS NULL OR pl.verified_via = ANY(sqlc.narg(verified_vias)::text[]))
AND    (sqlc.narg(gst_verified)::boolean IS NULL OR pl.gst_verified = sqlc.narg(gst_verified)::boolean)
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR pl.last_verified_at + interval '0' >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR pl.last_verified_at + interval '0' < sqlc.narg(to_at)::timestamptz)
AND    (sqlc.narg(q_tokens)::text[] IS NULL
        OR NOT EXISTS (SELECT 1 FROM unnest(sqlc.narg(q_tokens)::text[]) tok
                       WHERE NOT EXISTS (SELECT 1 FROM unnest(pl.search_tokens) t WHERE t LIKE tok || '%')))
AND    (pl.purchase_count, pl.id) < (sqlc.arg(cursor_num)::bigint, sqlc.arg(cursor_id)::uuid)
ORDER  BY pl.purchase_count DESC, pl.id DESC
LIMIT  sqlc.arg(page_size);

-- name: ListCatalogueFewestSlots :many
-- slots_left, fewest slots first (sold out first).
SELECT pl.id, pl.source_contact_id, pl.contact_name, pl.mobile_e164, pl.email, pl.pincode, pl.city, pl.district, pl.state_geo,
       pl.business_type, pl.medicine_system, pl.product_ranges, pl.order_value, pl.buy_timeline, pl.has_drug_licence, pl.has_gst,
       pl.gst_verified, pl.tier, pl.sale_limit, pl.purchase_count, pl.base_price_paisa, pl.price_override_paisa, pl.current_price_paisa,
       pl.listing_state, pl.unlisted_reason, pl.last_verified_at, pl.verified_via, (pl.consent_at IS NOT NULL)::boolean AS consent_recorded,
       pl.public_note, pl.dnc_on
FROM   platform.platform_leads pl
WHERE  (sqlc.narg(listing_state)::text IS NULL OR pl.listing_state = sqlc.narg(listing_state)::text)
AND    (sqlc.narg(open)::boolean IS NULL OR (pl.slots_left > 0) = sqlc.narg(open)::boolean)
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(verified_vias)::text[] IS NULL OR pl.verified_via = ANY(sqlc.narg(verified_vias)::text[]))
AND    (sqlc.narg(gst_verified)::boolean IS NULL OR pl.gst_verified = sqlc.narg(gst_verified)::boolean)
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR pl.last_verified_at + interval '0' >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR pl.last_verified_at + interval '0' < sqlc.narg(to_at)::timestamptz)
AND    (sqlc.narg(q_tokens)::text[] IS NULL
        OR NOT EXISTS (SELECT 1 FROM unnest(sqlc.narg(q_tokens)::text[]) tok
                       WHERE NOT EXISTS (SELECT 1 FROM unnest(pl.search_tokens) t WHERE t LIKE tok || '%')))
AND    (pl.slots_left, pl.id) > (sqlc.arg(cursor_num)::bigint, sqlc.arg(cursor_id)::uuid)
ORDER  BY pl.slots_left ASC, pl.id ASC
LIMIT  sqlc.arg(page_size);

-- name: ListCatalogueByMobile :many
-- A number is one lead (the registry keeps it so), read on idx_pl_mobile with the other filters as residual tests; no order, no cursor.
SELECT pl.id, pl.source_contact_id, pl.contact_name, pl.mobile_e164, pl.email, pl.pincode, pl.city, pl.district, pl.state_geo,
       pl.business_type, pl.medicine_system, pl.product_ranges, pl.order_value, pl.buy_timeline, pl.has_drug_licence, pl.has_gst,
       pl.gst_verified, pl.tier, pl.sale_limit, pl.purchase_count, pl.base_price_paisa, pl.price_override_paisa, pl.current_price_paisa,
       pl.listing_state, pl.unlisted_reason, pl.last_verified_at, pl.verified_via, (pl.consent_at IS NOT NULL)::boolean AS consent_recorded,
       pl.public_note, pl.dnc_on
FROM   platform.platform_leads pl
WHERE  pl.mobile_e164 = sqlc.arg(mobile)::text
AND    (sqlc.narg(listing_state)::text IS NULL OR pl.listing_state = sqlc.narg(listing_state)::text)
AND    (sqlc.narg(open)::boolean IS NULL OR (pl.slots_left > 0) = sqlc.narg(open)::boolean)
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(verified_vias)::text[] IS NULL OR pl.verified_via = ANY(sqlc.narg(verified_vias)::text[]))
AND    (sqlc.narg(gst_verified)::boolean IS NULL OR pl.gst_verified = sqlc.narg(gst_verified)::boolean)
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR pl.last_verified_at >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR pl.last_verified_at < sqlc.narg(to_at)::timestamptz)
LIMIT  sqlc.arg(page_size);

-- name: GetCatalogueLead :one
-- One lead with every fact staff see, read in the platform's scope.
SELECT pl.id, pl.source_contact_id, pl.contact_name, pl.mobile_e164, pl.email, pl.pincode, pl.city, pl.district, pl.state_geo,
       pl.business_type, pl.medicine_system, pl.product_ranges, pl.order_value, pl.buy_timeline, pl.has_drug_licence, pl.has_gst,
       pl.gst_verified, pl.tier, pl.sale_limit, pl.purchase_count, pl.base_price_paisa, pl.price_override_paisa, pl.current_price_paisa,
       pl.listing_state, pl.unlisted_reason, pl.last_verified_at, pl.verified_via, (pl.consent_at IS NOT NULL)::boolean AS consent_recorded,
       pl.public_note, pl.dnc_on, pl.street, pl.dosage_forms
FROM   platform.platform_leads pl
WHERE  pl.id = sqlc.arg(id)::uuid;

-- name: ListLeadBuyers :many
-- The companies that bought a lead (a failed purchase released its slot and is not a buyer), oldest first; the company's name is its
-- lead account's display name.
SELECT lp.tenant_id, COALESCE(la.company_name, '') AS company_name, lp.purchased_at, lp.state, lp.pricing_mode, lp.amount_paisa, lp.list_price_paisa
FROM   platform.lead_purchases lp
LEFT   JOIN platform.lead_accounts la ON la.tenant_id = lp.tenant_id
WHERE  lp.lead_id = sqlc.arg(lead_id)::uuid AND lp.state <> 'failed'
ORDER  BY lp.purchased_at ASC, lp.id ASC;

-- name: ListLeadTiers :many
SELECT code, default_sale_limit, base_price_paisa, updated_at, updated_by
FROM   platform.lead_tiers
ORDER  BY base_price_paisa ASC, code ASC;

-- name: UpdateLeadTier :execrows
UPDATE platform.lead_tiers
SET    default_sale_limit = sqlc.arg(default_sale_limit), base_price_paisa = sqlc.arg(base_price_paisa),
       updated_at = sqlc.arg(updated_at), updated_by = sqlc.arg(updated_by)
WHERE  code = sqlc.arg(code);

-- name: GetLeadDiscountRule :one
SELECT per_share_bps, cap_bps, updated_at, updated_by
FROM   platform.lead_discount_rule;

-- name: UpdateLeadDiscountRule :execrows
UPDATE platform.lead_discount_rule
SET    per_share_bps = sqlc.arg(per_share_bps), cap_bps = sqlc.arg(cap_bps),
       updated_at = sqlc.arg(updated_at), updated_by = sqlc.arg(updated_by);
