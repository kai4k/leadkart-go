-- Marketplace browse and lead detail (design w2-marketplace, call 3 and the browse contract): what a company sees of a lead
-- it has not bought. These statements read the lead's PUBLIC facts only: the masked name and masked pincode are columns
-- written when the lead is published (platformlead.MaskName / MaskPincode), so the real name, mobile, email, GSTIN, PAN,
-- street and full pincode are never selected, and never reach a reader, a DTO, a log line or an error. The pincode filter
-- reads the column in its WHERE only, with a prefix no longer than the masked pincode shows; the search reads search_tokens
-- (the lower-cased city, district, state and product ranges, all shown on the card).
--
-- Every browse statement is one sort over its own partial index (listing_state = 'listed' AND slots_left > 0), keyset on the sort
-- key and the id, with the company's own purchases of the lead left out. Optional filters are NULL when off: the reader runs them
-- under force_custom_plan (Transactor.JoinTxPgxTenantCustomPlans), so a parameter that is a constant folds away at plan time.
--
-- slots_left is a stored generated column (sale_limit - purchase_count), never the expression: under the row-level policy a user qual
-- is an index condition only if it is leakproof, and int4mi is not, so the expression's equality and keyset ran as a Filter and every
-- page re-read the pages before it. "Open" is `slots_left > 0` rather than `purchase_count < sale_limit` because the planner estimates a
-- column against a constant from the column's statistics and a column against a column by a default third.
--
-- A filter on a column other than the statement's sort key is a residual test of the walk of that sort's index and must never become
-- the index scan itself (the planner would then Sort every row in range, not one page). So the price, the verification time, the
-- slots left and the sale limit (`exclusive`) carry `+ 0` (or an interval of nothing) on every statement but the one that sorts by
-- them. The exclusive arm reads one stored column, `exclusive_open` (listed, a limit of one, the slot free), and nothing else of the
-- open test: the planner estimates a column from its own statistics, while the product of the three correlated equalities it replaces
-- underestimated the arm several times over and chose a Sort. Each sort has a partial index over that column (idx_pl_xopen_*) on its
-- own keys. BrowseSlots orders by slots_left, then last_verified_at, then id: every open exclusive lead holds one slot, so the slots term
-- is the constant 1 there (in the order and in the keyset) and the slots arm of the exclusive filter is the verified order, which walks
-- idx_pl_xopen_verified; no index of its own.
--
-- The purchases are left out by an anti join that does not apply to `exclusive`: an open exclusive lead (limit 1, count below it) has
-- no purchase by anyone that is not failed, because purchase_count is exactly a lead's non-failed purchases, written in the one save of
-- the lead (the request adds both, the failure takes both away; platformlead TestPurchaseCount_IsTheNonFailedPurchasesAfterEveryTransition
-- and the adapter test requireCountIsNonFailedRows pin it). There is no window to tolerate: both change in one transaction, so a
-- reader sees a lead's count and its purchases together; and a purchase that turns failed while the lead is still full only keeps the
-- lead out of the list until the same save frees the slot. The anti join's own condition ends with `exclusive IS NOT TRUE`, which
-- folds to false at plan time when the filter is on and leaves the join with an empty inner side.
-- The company's own customers (a lead it converted in CRM, by number) are left out too, `exclusive` or not. It is a scalar subquery,
-- not a NOT EXISTS, so it stays a per-row probe on the walk: as an anti join the planner may hash it and then Sort the whole set.
--
-- The plan gates (browse_reader_explain_integration_test.go) hold every filter, alone, under every sort to its sort index (no Seq Scan,
-- no Sort), and every sort, with and without `exclusive`, at cursors 10, 50 and 90 % through the set over three sizes of the exclusive
-- tier, with its keyset in the Index Cond of the scan node.

-- name: BrowseNewest :many
-- last_verified_at, newest first (the default).
SELECT pl.id, pl.masked_name, pl.masked_pincode, pl.city, pl.district, pl.state_geo, pl.business_type, pl.medicine_system,
       pl.product_ranges, pl.dosage_forms, pl.order_value, pl.buy_timeline, pl.has_drug_licence, pl.has_gst, pl.gst_verified,
       pl.tier, pl.sale_limit, pl.purchase_count, pl.current_price_paisa, pl.order_value_rank, pl.last_verified_at, pl.verified_via
FROM   platform.platform_leads pl
WHERE  (CASE WHEN sqlc.narg(exclusive) IS TRUE THEN pl.exclusive_open ELSE pl.listing_state = 'listed' AND pl.slots_left > 0 END)
AND    NOT EXISTS (SELECT 1 FROM platform.lead_purchases lp
                   WHERE lp.lead_id = pl.id AND lp.tenant_id = sqlc.arg(tenant)::uuid AND lp.state <> 'failed' AND sqlc.narg(exclusive) IS NOT TRUE)
  AND (SELECT true FROM platform.tenant_customer_phones c
       WHERE c.tenant_id = sqlc.arg(tenant)::uuid AND c.mobile_e164 = pl.mobile_e164 LIMIT 1) IS NOT TRUE
AND    (sqlc.narg(states)::text[] IS NULL OR pl.state_geo = ANY(sqlc.narg(states)::text[]))
AND    (sqlc.narg(districts)::text[] IS NULL OR pl.district = ANY(sqlc.narg(districts)::text[]))
AND    (sqlc.narg(cities)::text[] IS NULL OR pl.city = ANY(sqlc.narg(cities)::text[]))
AND    (sqlc.narg(pincode_prefixes)::text[] IS NULL
        OR EXISTS (SELECT 1 FROM unnest(sqlc.narg(pincode_prefixes)::text[]) p WHERE pl.pincode LIKE p || '%'))
AND    (sqlc.narg(business_types)::text[] IS NULL OR pl.business_type = ANY(sqlc.narg(business_types)::text[]))
AND    (sqlc.narg(medicine_systems)::text[] IS NULL OR pl.medicine_system = ANY(sqlc.narg(medicine_systems)::text[]))
AND    (sqlc.narg(order_values)::text[] IS NULL OR pl.order_value = ANY(sqlc.narg(order_values)::text[]))
AND    (sqlc.narg(buy_timelines)::text[] IS NULL OR pl.buy_timeline = ANY(sqlc.narg(buy_timelines)::text[]))
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(product_ranges)::text[] IS NULL OR pl.product_ranges && sqlc.narg(product_ranges)::text[])
AND    (sqlc.narg(dosage_forms)::text[] IS NULL OR pl.dosage_forms && sqlc.narg(dosage_forms)::text[])
AND    (sqlc.narg(has_drug_licence)::boolean IS NULL OR pl.has_drug_licence = sqlc.narg(has_drug_licence))
AND    (sqlc.narg(has_gst)::boolean IS NULL OR pl.has_gst = sqlc.narg(has_gst))
AND    (sqlc.narg(gst_verified)::boolean IS NULL OR pl.gst_verified = sqlc.narg(gst_verified))
AND    (sqlc.narg(exclusive)::boolean IS NULL OR sqlc.narg(exclusive) OR pl.sale_limit > 1)
AND    (sqlc.narg(price_min)::bigint IS NULL OR pl.current_price_paisa + 0 >= sqlc.narg(price_min))
AND    (sqlc.narg(price_max)::bigint IS NULL OR pl.current_price_paisa + 0 <= sqlc.narg(price_max))
AND    (sqlc.narg(verified_since)::timestamptz IS NULL OR pl.last_verified_at >= sqlc.narg(verified_since))
AND    (sqlc.narg(slots_min)::int IS NULL OR pl.slots_left + 0 >= sqlc.narg(slots_min))
AND    (sqlc.narg(q_tokens)::text[] IS NULL
        OR NOT EXISTS (SELECT 1 FROM unnest(sqlc.narg(q_tokens)::text[]) tok
                       WHERE NOT EXISTS (SELECT 1 FROM unnest(pl.search_tokens) t WHERE t LIKE tok || '%')))
AND    (sqlc.narg(lead_id)::uuid IS NULL OR pl.id = sqlc.narg(lead_id))
AND    (pl.last_verified_at, pl.id) < (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY pl.last_verified_at DESC, pl.id DESC
LIMIT  sqlc.arg(page_size);

-- name: BrowsePriceAsc :many
-- the price the next buyer pays, cheapest first.
SELECT pl.id, pl.masked_name, pl.masked_pincode, pl.city, pl.district, pl.state_geo, pl.business_type, pl.medicine_system,
       pl.product_ranges, pl.dosage_forms, pl.order_value, pl.buy_timeline, pl.has_drug_licence, pl.has_gst, pl.gst_verified,
       pl.tier, pl.sale_limit, pl.purchase_count, pl.current_price_paisa, pl.order_value_rank, pl.last_verified_at, pl.verified_via
FROM   platform.platform_leads pl
WHERE  (CASE WHEN sqlc.narg(exclusive) IS TRUE THEN pl.exclusive_open ELSE pl.listing_state = 'listed' AND pl.slots_left > 0 END)
AND    NOT EXISTS (SELECT 1 FROM platform.lead_purchases lp
                   WHERE lp.lead_id = pl.id AND lp.tenant_id = sqlc.arg(tenant)::uuid AND lp.state <> 'failed' AND sqlc.narg(exclusive) IS NOT TRUE)
  AND (SELECT true FROM platform.tenant_customer_phones c
       WHERE c.tenant_id = sqlc.arg(tenant)::uuid AND c.mobile_e164 = pl.mobile_e164 LIMIT 1) IS NOT TRUE
AND    (sqlc.narg(states)::text[] IS NULL OR pl.state_geo = ANY(sqlc.narg(states)::text[]))
AND    (sqlc.narg(districts)::text[] IS NULL OR pl.district = ANY(sqlc.narg(districts)::text[]))
AND    (sqlc.narg(cities)::text[] IS NULL OR pl.city = ANY(sqlc.narg(cities)::text[]))
AND    (sqlc.narg(pincode_prefixes)::text[] IS NULL
        OR EXISTS (SELECT 1 FROM unnest(sqlc.narg(pincode_prefixes)::text[]) p WHERE pl.pincode LIKE p || '%'))
AND    (sqlc.narg(business_types)::text[] IS NULL OR pl.business_type = ANY(sqlc.narg(business_types)::text[]))
AND    (sqlc.narg(medicine_systems)::text[] IS NULL OR pl.medicine_system = ANY(sqlc.narg(medicine_systems)::text[]))
AND    (sqlc.narg(order_values)::text[] IS NULL OR pl.order_value = ANY(sqlc.narg(order_values)::text[]))
AND    (sqlc.narg(buy_timelines)::text[] IS NULL OR pl.buy_timeline = ANY(sqlc.narg(buy_timelines)::text[]))
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(product_ranges)::text[] IS NULL OR pl.product_ranges && sqlc.narg(product_ranges)::text[])
AND    (sqlc.narg(dosage_forms)::text[] IS NULL OR pl.dosage_forms && sqlc.narg(dosage_forms)::text[])
AND    (sqlc.narg(has_drug_licence)::boolean IS NULL OR pl.has_drug_licence = sqlc.narg(has_drug_licence))
AND    (sqlc.narg(has_gst)::boolean IS NULL OR pl.has_gst = sqlc.narg(has_gst))
AND    (sqlc.narg(gst_verified)::boolean IS NULL OR pl.gst_verified = sqlc.narg(gst_verified))
AND    (sqlc.narg(exclusive)::boolean IS NULL OR sqlc.narg(exclusive) OR pl.sale_limit > 1)
AND    (sqlc.narg(price_min)::bigint IS NULL OR pl.current_price_paisa >= sqlc.narg(price_min))
AND    (sqlc.narg(price_max)::bigint IS NULL OR pl.current_price_paisa <= sqlc.narg(price_max))
AND    (sqlc.narg(verified_since)::timestamptz IS NULL OR pl.last_verified_at + interval '0 seconds' >= sqlc.narg(verified_since))
AND    (sqlc.narg(slots_min)::int IS NULL OR pl.slots_left + 0 >= sqlc.narg(slots_min))
AND    (sqlc.narg(q_tokens)::text[] IS NULL
        OR NOT EXISTS (SELECT 1 FROM unnest(sqlc.narg(q_tokens)::text[]) tok
                       WHERE NOT EXISTS (SELECT 1 FROM unnest(pl.search_tokens) t WHERE t LIKE tok || '%')))
AND    (pl.current_price_paisa, pl.id) > (sqlc.arg(cursor_num)::bigint, sqlc.arg(cursor_id)::uuid)
ORDER  BY pl.current_price_paisa ASC, pl.id ASC
LIMIT  sqlc.arg(page_size);

-- name: BrowsePriceDesc :many
-- the price the next buyer pays, dearest first.
SELECT pl.id, pl.masked_name, pl.masked_pincode, pl.city, pl.district, pl.state_geo, pl.business_type, pl.medicine_system,
       pl.product_ranges, pl.dosage_forms, pl.order_value, pl.buy_timeline, pl.has_drug_licence, pl.has_gst, pl.gst_verified,
       pl.tier, pl.sale_limit, pl.purchase_count, pl.current_price_paisa, pl.order_value_rank, pl.last_verified_at, pl.verified_via
FROM   platform.platform_leads pl
WHERE  (CASE WHEN sqlc.narg(exclusive) IS TRUE THEN pl.exclusive_open ELSE pl.listing_state = 'listed' AND pl.slots_left > 0 END)
AND    NOT EXISTS (SELECT 1 FROM platform.lead_purchases lp
                   WHERE lp.lead_id = pl.id AND lp.tenant_id = sqlc.arg(tenant)::uuid AND lp.state <> 'failed' AND sqlc.narg(exclusive) IS NOT TRUE)
  AND (SELECT true FROM platform.tenant_customer_phones c
       WHERE c.tenant_id = sqlc.arg(tenant)::uuid AND c.mobile_e164 = pl.mobile_e164 LIMIT 1) IS NOT TRUE
AND    (sqlc.narg(states)::text[] IS NULL OR pl.state_geo = ANY(sqlc.narg(states)::text[]))
AND    (sqlc.narg(districts)::text[] IS NULL OR pl.district = ANY(sqlc.narg(districts)::text[]))
AND    (sqlc.narg(cities)::text[] IS NULL OR pl.city = ANY(sqlc.narg(cities)::text[]))
AND    (sqlc.narg(pincode_prefixes)::text[] IS NULL
        OR EXISTS (SELECT 1 FROM unnest(sqlc.narg(pincode_prefixes)::text[]) p WHERE pl.pincode LIKE p || '%'))
AND    (sqlc.narg(business_types)::text[] IS NULL OR pl.business_type = ANY(sqlc.narg(business_types)::text[]))
AND    (sqlc.narg(medicine_systems)::text[] IS NULL OR pl.medicine_system = ANY(sqlc.narg(medicine_systems)::text[]))
AND    (sqlc.narg(order_values)::text[] IS NULL OR pl.order_value = ANY(sqlc.narg(order_values)::text[]))
AND    (sqlc.narg(buy_timelines)::text[] IS NULL OR pl.buy_timeline = ANY(sqlc.narg(buy_timelines)::text[]))
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(product_ranges)::text[] IS NULL OR pl.product_ranges && sqlc.narg(product_ranges)::text[])
AND    (sqlc.narg(dosage_forms)::text[] IS NULL OR pl.dosage_forms && sqlc.narg(dosage_forms)::text[])
AND    (sqlc.narg(has_drug_licence)::boolean IS NULL OR pl.has_drug_licence = sqlc.narg(has_drug_licence))
AND    (sqlc.narg(has_gst)::boolean IS NULL OR pl.has_gst = sqlc.narg(has_gst))
AND    (sqlc.narg(gst_verified)::boolean IS NULL OR pl.gst_verified = sqlc.narg(gst_verified))
AND    (sqlc.narg(exclusive)::boolean IS NULL OR sqlc.narg(exclusive) OR pl.sale_limit > 1)
AND    (sqlc.narg(price_min)::bigint IS NULL OR pl.current_price_paisa >= sqlc.narg(price_min))
AND    (sqlc.narg(price_max)::bigint IS NULL OR pl.current_price_paisa <= sqlc.narg(price_max))
AND    (sqlc.narg(verified_since)::timestamptz IS NULL OR pl.last_verified_at + interval '0 seconds' >= sqlc.narg(verified_since))
AND    (sqlc.narg(slots_min)::int IS NULL OR pl.slots_left + 0 >= sqlc.narg(slots_min))
AND    (sqlc.narg(q_tokens)::text[] IS NULL
        OR NOT EXISTS (SELECT 1 FROM unnest(sqlc.narg(q_tokens)::text[]) tok
                       WHERE NOT EXISTS (SELECT 1 FROM unnest(pl.search_tokens) t WHERE t LIKE tok || '%')))
AND    (pl.current_price_paisa, pl.id) < (sqlc.arg(cursor_num)::bigint, sqlc.arg(cursor_id)::uuid)
ORDER  BY pl.current_price_paisa DESC, pl.id DESC
LIMIT  sqlc.arg(page_size);

-- name: BrowseSlots :many
-- slots left, most first, then most recently verified (every open exclusive lead holds one slot, so there it is the verified order).
SELECT pl.id, pl.masked_name, pl.masked_pincode, pl.city, pl.district, pl.state_geo, pl.business_type, pl.medicine_system,
       pl.product_ranges, pl.dosage_forms, pl.order_value, pl.buy_timeline, pl.has_drug_licence, pl.has_gst, pl.gst_verified,
       pl.tier, pl.sale_limit, pl.purchase_count, pl.current_price_paisa, pl.order_value_rank, pl.last_verified_at, pl.verified_via
FROM   platform.platform_leads pl
WHERE  (CASE WHEN sqlc.narg(exclusive) IS TRUE THEN pl.exclusive_open ELSE pl.listing_state = 'listed' AND pl.slots_left > 0 END)
AND    NOT EXISTS (SELECT 1 FROM platform.lead_purchases lp
                   WHERE lp.lead_id = pl.id AND lp.tenant_id = sqlc.arg(tenant)::uuid AND lp.state <> 'failed' AND sqlc.narg(exclusive) IS NOT TRUE)
  AND (SELECT true FROM platform.tenant_customer_phones c
       WHERE c.tenant_id = sqlc.arg(tenant)::uuid AND c.mobile_e164 = pl.mobile_e164 LIMIT 1) IS NOT TRUE
AND    (sqlc.narg(states)::text[] IS NULL OR pl.state_geo = ANY(sqlc.narg(states)::text[]))
AND    (sqlc.narg(districts)::text[] IS NULL OR pl.district = ANY(sqlc.narg(districts)::text[]))
AND    (sqlc.narg(cities)::text[] IS NULL OR pl.city = ANY(sqlc.narg(cities)::text[]))
AND    (sqlc.narg(pincode_prefixes)::text[] IS NULL
        OR EXISTS (SELECT 1 FROM unnest(sqlc.narg(pincode_prefixes)::text[]) p WHERE pl.pincode LIKE p || '%'))
AND    (sqlc.narg(business_types)::text[] IS NULL OR pl.business_type = ANY(sqlc.narg(business_types)::text[]))
AND    (sqlc.narg(medicine_systems)::text[] IS NULL OR pl.medicine_system = ANY(sqlc.narg(medicine_systems)::text[]))
AND    (sqlc.narg(order_values)::text[] IS NULL OR pl.order_value = ANY(sqlc.narg(order_values)::text[]))
AND    (sqlc.narg(buy_timelines)::text[] IS NULL OR pl.buy_timeline = ANY(sqlc.narg(buy_timelines)::text[]))
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(product_ranges)::text[] IS NULL OR pl.product_ranges && sqlc.narg(product_ranges)::text[])
AND    (sqlc.narg(dosage_forms)::text[] IS NULL OR pl.dosage_forms && sqlc.narg(dosage_forms)::text[])
AND    (sqlc.narg(has_drug_licence)::boolean IS NULL OR pl.has_drug_licence = sqlc.narg(has_drug_licence))
AND    (sqlc.narg(has_gst)::boolean IS NULL OR pl.has_gst = sqlc.narg(has_gst))
AND    (sqlc.narg(gst_verified)::boolean IS NULL OR pl.gst_verified = sqlc.narg(gst_verified))
AND    (sqlc.narg(exclusive)::boolean IS NULL OR sqlc.narg(exclusive) OR pl.sale_limit > 1)
AND    (sqlc.narg(price_min)::bigint IS NULL OR pl.current_price_paisa + 0 >= sqlc.narg(price_min))
AND    (sqlc.narg(price_max)::bigint IS NULL OR pl.current_price_paisa + 0 <= sqlc.narg(price_max))
AND    (sqlc.narg(verified_since)::timestamptz IS NULL OR pl.last_verified_at + interval '0 seconds' >= sqlc.narg(verified_since))
AND    (sqlc.narg(slots_min)::int IS NULL OR pl.slots_left >= sqlc.narg(slots_min))
AND    (sqlc.narg(q_tokens)::text[] IS NULL
        OR NOT EXISTS (SELECT 1 FROM unnest(sqlc.narg(q_tokens)::text[]) tok
                       WHERE NOT EXISTS (SELECT 1 FROM unnest(pl.search_tokens) t WHERE t LIKE tok || '%')))
AND    (CASE WHEN sqlc.narg(exclusive) IS TRUE THEN (pl.last_verified_at, pl.id) < (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
            ELSE (pl.slots_left, pl.last_verified_at, pl.id) < (sqlc.arg(cursor_num)::int, sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid) END)
ORDER  BY (CASE WHEN sqlc.narg(exclusive) IS TRUE THEN 1 ELSE pl.slots_left END) DESC, pl.last_verified_at DESC, pl.id DESC
LIMIT  sqlc.arg(page_size);

-- name: BrowseOrderValue :many
-- the order value the lead plans, highest first, then newest.
SELECT pl.id, pl.masked_name, pl.masked_pincode, pl.city, pl.district, pl.state_geo, pl.business_type, pl.medicine_system,
       pl.product_ranges, pl.dosage_forms, pl.order_value, pl.buy_timeline, pl.has_drug_licence, pl.has_gst, pl.gst_verified,
       pl.tier, pl.sale_limit, pl.purchase_count, pl.current_price_paisa, pl.order_value_rank, pl.last_verified_at, pl.verified_via
FROM   platform.platform_leads pl
WHERE  (CASE WHEN sqlc.narg(exclusive) IS TRUE THEN pl.exclusive_open ELSE pl.listing_state = 'listed' AND pl.slots_left > 0 END)
AND    NOT EXISTS (SELECT 1 FROM platform.lead_purchases lp
                   WHERE lp.lead_id = pl.id AND lp.tenant_id = sqlc.arg(tenant)::uuid AND lp.state <> 'failed' AND sqlc.narg(exclusive) IS NOT TRUE)
  AND (SELECT true FROM platform.tenant_customer_phones c
       WHERE c.tenant_id = sqlc.arg(tenant)::uuid AND c.mobile_e164 = pl.mobile_e164 LIMIT 1) IS NOT TRUE
AND    (sqlc.narg(states)::text[] IS NULL OR pl.state_geo = ANY(sqlc.narg(states)::text[]))
AND    (sqlc.narg(districts)::text[] IS NULL OR pl.district = ANY(sqlc.narg(districts)::text[]))
AND    (sqlc.narg(cities)::text[] IS NULL OR pl.city = ANY(sqlc.narg(cities)::text[]))
AND    (sqlc.narg(pincode_prefixes)::text[] IS NULL
        OR EXISTS (SELECT 1 FROM unnest(sqlc.narg(pincode_prefixes)::text[]) p WHERE pl.pincode LIKE p || '%'))
AND    (sqlc.narg(business_types)::text[] IS NULL OR pl.business_type = ANY(sqlc.narg(business_types)::text[]))
AND    (sqlc.narg(medicine_systems)::text[] IS NULL OR pl.medicine_system = ANY(sqlc.narg(medicine_systems)::text[]))
AND    (sqlc.narg(order_values)::text[] IS NULL OR pl.order_value = ANY(sqlc.narg(order_values)::text[]))
AND    (sqlc.narg(buy_timelines)::text[] IS NULL OR pl.buy_timeline = ANY(sqlc.narg(buy_timelines)::text[]))
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(product_ranges)::text[] IS NULL OR pl.product_ranges && sqlc.narg(product_ranges)::text[])
AND    (sqlc.narg(dosage_forms)::text[] IS NULL OR pl.dosage_forms && sqlc.narg(dosage_forms)::text[])
AND    (sqlc.narg(has_drug_licence)::boolean IS NULL OR pl.has_drug_licence = sqlc.narg(has_drug_licence))
AND    (sqlc.narg(has_gst)::boolean IS NULL OR pl.has_gst = sqlc.narg(has_gst))
AND    (sqlc.narg(gst_verified)::boolean IS NULL OR pl.gst_verified = sqlc.narg(gst_verified))
AND    (sqlc.narg(exclusive)::boolean IS NULL OR sqlc.narg(exclusive) OR pl.sale_limit > 1)
AND    (sqlc.narg(price_min)::bigint IS NULL OR pl.current_price_paisa + 0 >= sqlc.narg(price_min))
AND    (sqlc.narg(price_max)::bigint IS NULL OR pl.current_price_paisa + 0 <= sqlc.narg(price_max))
AND    (sqlc.narg(verified_since)::timestamptz IS NULL OR pl.last_verified_at + interval '0 seconds' >= sqlc.narg(verified_since))
AND    (sqlc.narg(slots_min)::int IS NULL OR pl.slots_left + 0 >= sqlc.narg(slots_min))
AND    (sqlc.narg(q_tokens)::text[] IS NULL
        OR NOT EXISTS (SELECT 1 FROM unnest(sqlc.narg(q_tokens)::text[]) tok
                       WHERE NOT EXISTS (SELECT 1 FROM unnest(pl.search_tokens) t WHERE t LIKE tok || '%')))
AND    (pl.order_value_rank, pl.last_verified_at, pl.id) < (sqlc.arg(cursor_rank)::smallint, sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY pl.order_value_rank DESC, pl.last_verified_at DESC, pl.id DESC
LIMIT  sqlc.arg(page_size);

-- name: GetMarketplaceLead :one
-- One lead as a company sees it, read under the company's own scope: row level security shows a lead while it is listed
-- with a slot left, or while the company holds a purchase of it that did not fail; any other lead is no row. The purchase
-- columns are the company's live purchase of it (empty when it holds none). Nothing of the lead's identity is selected.
SELECT pl.id, pl.source_contact_id, pl.masked_name, pl.masked_pincode, pl.city, pl.district, pl.state_geo, pl.business_type,
       pl.medicine_system, pl.product_ranges, pl.dosage_forms, pl.order_value, pl.buy_timeline, pl.has_drug_licence,
       pl.has_gst, pl.gst_verified, pl.tier, pl.sale_limit, pl.purchase_count, pl.current_price_paisa, pl.base_price_paisa,
       pl.price_override_paisa, pl.order_value_rank, pl.last_verified_at, pl.verified_via, pl.public_note,
       (pl.consent_at IS NOT NULL)::boolean AS consent_recorded, pl.listing_state,
       lp.id AS purchase_id
FROM   platform.platform_leads pl
LEFT   JOIN platform.lead_purchases lp
       ON lp.lead_id = pl.id AND lp.tenant_id = sqlc.arg(tenant)::uuid AND lp.state <> 'failed'
WHERE  pl.id = sqlc.arg(id)::uuid
  AND (lp.id IS NOT NULL OR NOT EXISTS (SELECT 1 FROM platform.tenant_customer_phones c
                                        WHERE c.tenant_id = sqlc.arg(tenant)::uuid AND c.mobile_e164 = pl.mobile_e164));

-- name: ListLeadVerificationHistory :many
-- What the storefront shows of a lead's verification: when each call happened and how it ended. Never the notes, never the
-- staff member (design call 10). Read in the platform's scope, after the lead itself was read in the company's.
SELECT logged_at, outcome_code
FROM   platform.verification_calls
WHERE  contact_id = $1
ORDER  BY logged_at ASC, id ASC;

-- name: MarketplaceLeadVisible :one
-- Whether the company may see the lead at all, read under its own scope (row level security): an existence probe, no lead column.
SELECT EXISTS (
    SELECT 1 FROM platform.platform_leads pl
    WHERE pl.id = sqlc.arg(id)::uuid
      AND (NOT EXISTS (SELECT 1 FROM platform.tenant_customer_phones c
                       WHERE c.tenant_id = sqlc.arg(tenant)::uuid AND c.mobile_e164 = pl.mobile_e164)
           OR EXISTS (SELECT 1 FROM platform.lead_purchases lp
                      WHERE lp.lead_id = pl.id AND lp.tenant_id = sqlc.arg(tenant)::uuid AND lp.state <> 'failed'))
)::boolean AS visible;
