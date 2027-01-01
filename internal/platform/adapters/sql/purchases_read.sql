-- Platform module — a company's purchases as a list (My purchases). Read in the company's scope: RLS shows a company its own
-- purchase rows only. One statement per offered sort, each walking idx_lp_tenant_purchased, each bound by a keyset (the first
-- page included); the optional filters are arms folded by a custom plan. The lead's facts are joined only while the purchase
-- did not fail (a failed purchase released the lead: its facts are NULL, and nothing about the lead is shown). A tier or a search
-- filter therefore leaves a failed purchase out; the state filter finds it.

-- name: ListTenantPurchasesNewest :many
-- purchased_at, newest first (the default).
SELECT lp.id, lp.lead_id, lp.tenant_id, lp.created_by_membership_id, lp.state, lp.pricing_mode, lp.list_price_paisa,
       lp.amount_paisa, lp.failure_code, lp.purchased_at, lp.requested_at, lp.confirmed_at, lp.failed_at, lp.crm_lead_id, lp.crm_linked_existing, lp.version,
       pl.masked_name AS lead_masked_name, pl.city AS lead_city, pl.district AS lead_district, pl.state_geo AS lead_state,
       pl.tier AS lead_tier
FROM   platform.lead_purchases lp
LEFT   JOIN platform.platform_leads pl ON pl.id = lp.lead_id AND lp.state <> 'failed'
WHERE  lp.tenant_id = sqlc.arg(tenant)::uuid
AND    (sqlc.narg(membership)::uuid IS NULL OR lp.created_by_membership_id = sqlc.narg(membership)::uuid)
AND    (sqlc.narg(states)::text[] IS NULL OR lp.state = ANY(sqlc.narg(states)::text[]))
AND    (sqlc.narg(pricing_modes)::text[] IS NULL OR lp.pricing_mode = ANY(sqlc.narg(pricing_modes)::text[]))
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR lp.purchased_at >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR lp.purchased_at < sqlc.narg(to_at)::timestamptz)
AND    (sqlc.narg(q_tokens)::text[] IS NULL
        OR (pl.id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM unnest(sqlc.narg(q_tokens)::text[]) tok
                       WHERE NOT EXISTS (SELECT 1 FROM unnest(pl.search_tokens) t WHERE t LIKE tok || '%'))))
AND    (lp.purchased_at, lp.id) < (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY lp.purchased_at DESC, lp.id DESC
LIMIT  sqlc.arg(page_size);

-- name: ListTenantPurchasesOldest :many
-- purchased_at, oldest first.
SELECT lp.id, lp.lead_id, lp.tenant_id, lp.created_by_membership_id, lp.state, lp.pricing_mode, lp.list_price_paisa,
       lp.amount_paisa, lp.failure_code, lp.purchased_at, lp.requested_at, lp.confirmed_at, lp.failed_at, lp.crm_lead_id, lp.crm_linked_existing, lp.version,
       pl.masked_name AS lead_masked_name, pl.city AS lead_city, pl.district AS lead_district, pl.state_geo AS lead_state,
       pl.tier AS lead_tier
FROM   platform.lead_purchases lp
LEFT   JOIN platform.platform_leads pl ON pl.id = lp.lead_id AND lp.state <> 'failed'
WHERE  lp.tenant_id = sqlc.arg(tenant)::uuid
AND    (sqlc.narg(membership)::uuid IS NULL OR lp.created_by_membership_id = sqlc.narg(membership)::uuid)
AND    (sqlc.narg(states)::text[] IS NULL OR lp.state = ANY(sqlc.narg(states)::text[]))
AND    (sqlc.narg(pricing_modes)::text[] IS NULL OR lp.pricing_mode = ANY(sqlc.narg(pricing_modes)::text[]))
AND    (sqlc.narg(tiers)::text[] IS NULL OR pl.tier = ANY(sqlc.narg(tiers)::text[]))
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR lp.purchased_at >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR lp.purchased_at < sqlc.narg(to_at)::timestamptz)
AND    (sqlc.narg(q_tokens)::text[] IS NULL
        OR (pl.id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM unnest(sqlc.narg(q_tokens)::text[]) tok
                       WHERE NOT EXISTS (SELECT 1 FROM unnest(pl.search_tokens) t WHERE t LIKE tok || '%'))))
AND    (lp.purchased_at, lp.id) > (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY lp.purchased_at ASC, lp.id ASC
LIMIT  sqlc.arg(page_size);
