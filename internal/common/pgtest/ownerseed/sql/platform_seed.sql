-- Test-only bulk seeds run as the schema owner for the plan gates (ADR 0004: tests write no SQL of their own).
-- Each statement copies one real row, so every NOT NULL column holds a realistic value, and spreads the keys.

-- name: SeedContactUploads :exec
INSERT INTO platform.contact_uploads
SELECT (jsonb_populate_record(NULL::platform.contact_uploads, to_jsonb(t) || jsonb_build_object(
  'id', md5('u-' || g)::uuid, 'uploaded_at', timestamptz '2026-12-01' - (g || ' minutes')::interval))).*
FROM platform.contact_uploads t, generate_series(1, sqlc.arg(n)::int) g
WHERE t.id = (SELECT id FROM platform.contact_uploads LIMIT 1);

-- name: SeedBulkContacts :exec
-- Copies the one real contact n times, each with its own id and mobile.
INSERT INTO platform.unverified_contacts (id, state, rejection_reason, rejection_reason_code, busy_callback_at, busy_callback_end_at, platform_lead_id, contact_name, mobile_e164, email,
	pincode, city, district, state_geo, street, has_drug_licence, has_gst, gst_number, has_pan, pan_number, business_type, medicine_system,
	product_ranges, dosage_forms, order_value, buy_timeline, created_at, created_by_membership_id, verified_at, verified_by_membership_id,
	rejected_at, rejected_by_membership_id)
SELECT id, state, rejection_reason, rejection_reason_code, busy_callback_at, busy_callback_end_at, platform_lead_id, contact_name, mobile_e164, email,
	pincode, city, district, state_geo, street, has_drug_licence, has_gst, gst_number, has_pan, pan_number, business_type, medicine_system,
	product_ranges, dosage_forms, order_value, buy_timeline, created_at, created_by_membership_id, verified_at, verified_by_membership_id,
	rejected_at, rejected_by_membership_id FROM (SELECT (jsonb_populate_record(NULL::platform.unverified_contacts, to_jsonb(t) ||
  jsonb_build_object('id', md5('c-' || g)::uuid, 'mobile_e164', '+9199' || lpad(g::text, 8, '0')))).*
FROM platform.unverified_contacts t, generate_series(1, sqlc.arg(n)::int) g
WHERE t.id = (SELECT id FROM platform.unverified_contacts ORDER BY created_at LIMIT 1)) c;

-- name: SeedBulkLeads :exec
-- Copies the one real lead n times: a tenth unlisted, three tenths sold out, the rest with slots; prices, times, states, ranks,
-- sale limits (an eighth exclusive, a quarter of five slots) and every browse filter's column spread.
INSERT INTO platform.platform_leads (id, source_contact_id, contact_name, mobile_e164, email, pincode, city, district, state_geo, street, has_drug_licence, has_gst,
	gst_number, gst_verified, has_pan, pan_number, business_type, medicine_system, product_ranges, dosage_forms, order_value, buy_timeline,
	verified_at, verified_by_membership_id, created_at, tier, sale_limit, listing_state, base_price_paisa, price_override_paisa, purchase_count,
	current_price_paisa, order_value_rank, last_verified_at, verified_via, consent_at, consent_asked_by, public_note, unlisted_reason,
	search_tokens, version, masked_name, masked_pincode, dnc_version, dnc_on)
SELECT id, source_contact_id, contact_name, mobile_e164, email, pincode, city, district, state_geo, street, has_drug_licence, has_gst,
	gst_number, gst_verified, has_pan, pan_number, business_type, medicine_system, product_ranges, dosage_forms, order_value, buy_timeline,
	verified_at, verified_by_membership_id, created_at, tier, sale_limit, listing_state, base_price_paisa, price_override_paisa, purchase_count,
	current_price_paisa, order_value_rank, last_verified_at, verified_via, consent_at, consent_asked_by, public_note, unlisted_reason,
	search_tokens, version, masked_name, masked_pincode, dnc_version, dnc_on FROM (SELECT (jsonb_populate_record(NULL::platform.platform_leads, to_jsonb(t) || jsonb_build_object(
  'id', md5('l-' || g)::uuid, 'source_contact_id', md5('c-' || g)::uuid,
  'mobile_e164', '+9199' || lpad(g::text, 8, '0'),
  'listing_state', CASE WHEN g % 10 = 0 THEN 'unlisted' ELSE 'listed' END,
  'sale_limit', CASE g % 8 WHEN 0 THEN 1 WHEN 1 THEN 5 WHEN 2 THEN 5 ELSE 3 END,
  'purchase_count', CASE WHEN g % 10 BETWEEN 1 AND 3 THEN (CASE g % 8 WHEN 0 THEN 1 WHEN 1 THEN 5 WHEN 2 THEN 5 ELSE 3 END)
                         WHEN g % 8 = 0 THEN 0 ELSE g % 3 END,
  'current_price_paisa', 20000 + (g * 37) % 90000, 'order_value_rank', g % 5,
  'last_verified_at', timestamptz '2026-06-01' - ((g * 13) || ' minutes')::interval,
  'state_geo', (ARRAY['Maharashtra','Goa','Gujarat','Kerala','Punjab','Delhi'])[1 + g % 6],
  'city', (ARRAY['Pune','Panaji','Surat','Kochi','Amritsar','Delhi'])[1 + g % 6],
  'district', (ARRAY['Pune','North Goa','Surat','Ernakulam','Amritsar','New Delhi'])[1 + g % 6],
  'pincode', (ARRAY['411','403','395','682','143','110'])[1 + g % 6] || lpad((g % 1000)::text, 3, '0'),
  'business_type', CASE WHEN g % 4 = 0 THEN 'ThirdParty' ELSE 'PCD' END,
  'medicine_system', CASE WHEN g % 5 = 0 THEN 'Ayurvedic' ELSE 'Allopathic' END,
  'order_value', (ARRAY['Below5000','Upto25000','Upto50000','Above50000'])[1 + g % 4],
  'buy_timeline', (ARRAY['WithinWeek','Within15Days','WithinMonth'])[1 + g % 3],
  'tier', (ARRAY['standard','standard','standard','priority','premium'])[1 + g % 5],
  'product_ranges', jsonb_build_array((ARRAY['Antibiotics','Cardiac','Diabetic','Derma'])[1 + g % 4]),
  'dosage_forms', jsonb_build_array((ARRAY['Tablet','Capsule','Syrup'])[1 + g % 3]),
  'has_drug_licence', g % 3 <> 0, 'has_gst', g % 2 = 0, 'gst_verified', g % 4 = 0,
  'search_tokens', jsonb_build_array((ARRAY['pune','panaji','surat','kochi','amritsar','delhi'])[1 + g % 6],
                                     (ARRAY['antibiotics','cardiac','diabetic','derma'])[1 + g % 4])))).*
FROM platform.platform_leads t, generate_series(1, sqlc.arg(n)::int) g
WHERE t.id = (SELECT id FROM platform.platform_leads ORDER BY created_at LIMIT 1)) c;

-- name: SeedBudgetContacts :exec
-- n verified contacts one minute apart from 2026-06-01, "Plain Contact" but "Rare Pharma" at the rare positions; position g holds +9166 + g.
INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
  has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
SELECT gen_random_uuid(), 'verified', CASE WHEN g = ANY(sqlc.arg(rare)::int[]) THEN 'Rare Pharma' ELSE 'Plain Contact' END,
       '+9166' || lpad(g::text, 8, '0'), '411001', 'Pune', 'Pune', 'Maharashtra', true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days',
       timestamptz '2026-06-01' + (g || ' minutes')::interval, gen_random_uuid()
FROM generate_series(1, sqlc.arg(n)::int) g;

-- name: SeedTiedContacts :exec
-- n contacts seven to a created_at, verified and rejected three to one, "Rare Pharma" at the rare positions.
INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
  has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
SELECT gen_random_uuid(), CASE WHEN g % 4 = 0 THEN 'rejected' ELSE 'verified' END, CASE WHEN g = ANY(sqlc.arg(rare)::int[]) THEN 'Rare Pharma' ELSE 'Plain Contact' END,
       '+9166' || lpad(g::text, 8, '0'), '411001', 'Pune', 'Pune', 'Maharashtra', true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days',
       timestamptz '2026-06-01' + ((g / 7) || ' minutes')::interval, gen_random_uuid()
FROM generate_series(1, sqlc.arg(n)::int) g;

-- name: SeedSmallCityContacts :exec
-- 300 verified contacts of one small city (Margao, in Goa).
INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
  has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
SELECT gen_random_uuid(), 'verified', 'Margao Traders', '+9155' || lpad(g::text, 8, '0'), '403601', 'Margao', 'South Goa', 'Goa',
       true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days', timestamptz '2025-01-01' + (g * 40 || ' minutes')::interval, gen_random_uuid()
FROM generate_series(1, 300) g;

-- name: SeedMobileHolders :exec
-- n contacts holding one mobile number, one minute apart from 2025-01-20: all rejected but the last, which is verified.
INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
  has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
SELECT gen_random_uuid(), CASE WHEN g = sqlc.arg(n)::int THEN 'verified' ELSE 'rejected' END, 'Holder ' || g, sqlc.arg(mobile)::text, '411001', 'Pune', 'Pune', 'Maharashtra',
       true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days', timestamptz '2025-01-20' + (g || ' minutes')::interval, gen_random_uuid()
FROM generate_series(1, sqlc.arg(n)::int) g;

-- name: SeedDominantCityContacts :exec
-- n verified or rejected contacts of one dominant city (Mumbai), created in 2024.
INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
  has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id)
SELECT gen_random_uuid(), CASE WHEN g % 4 = 0 THEN 'rejected' ELSE 'verified' END, 'Dominant Traders', '+9144' || lpad(g::text, 8, '0'), '400001', 'Mumbai', 'Mumbai', 'Maharashtra',
       true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days', timestamptz '2024-01-01' + (g || ' minutes')::interval, gen_random_uuid()
FROM generate_series(1, sqlc.arg(n)::int) g;

-- name: SeedDueBusyContacts :exec
-- n busy contacts whose callback windows began long ago (hourly from 2025-06-01).
INSERT INTO platform.unverified_contacts (id, state, contact_name, mobile_e164, pincode, city, district, state_geo,
  has_drug_licence, has_gst, has_pan, business_type, medicine_system, order_value, buy_timeline, created_at, created_by_membership_id,
  busy_callback_at, busy_callback_end_at)
SELECT gen_random_uuid(), 'busy', 'Due Contact', '+9133' || lpad(g::text, 8, '0'), '411001', 'Pune', 'Pune', 'Maharashtra', true, true, true, 'PCD', 'Allopathic', 'Upto25000', 'Within15Days',
       timestamptz '2025-02-01' + (g || ' minutes')::interval, gen_random_uuid(),
       timestamptz '2025-06-01' + ((g - 1) || ' hours')::interval, timestamptz '2025-06-01' + (g || ' hours')::interval
FROM generate_series(1, sqlc.arg(n)::int) g;
