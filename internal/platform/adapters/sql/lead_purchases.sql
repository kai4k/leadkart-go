-- Platform module — marketplace purchase + tier queries. Per ADR 0065 and the purchase saga (ADR 0086).

-- name: InsertLeadPurchase :exec
-- A purchase request: pending, holding a slot, with no amount until the account charges it. One live purchase per
-- company and lead (the partial unique index uq_lp_lead_tenant_live); a failed one does not count.
INSERT INTO platform.lead_purchases (
    id, lead_id, tenant_id, created_by_membership_id, purchased_at, requested_at, state,
    list_price_paisa, assign_to_membership_id
) VALUES (
    $1, $2, $3, $4, $5, $5, $6, $7, $8
);

-- name: UpdateLeadPurchase :exec
-- A purchase that changed: the account's answer (confirmed with mode and amount, or failed with the code), a Try again (the
-- request time restarts), or the CRM lead the confirmed purchase landed on.
UPDATE platform.lead_purchases SET
    state = $2, pricing_mode = $3, amount_paisa = $4, failure_code = $5, confirmed_at = $6, failed_at = $7, requested_at = $8,
    crm_lead_id = $9, crm_linked_existing = $10
WHERE id = $1;

-- name: ListLeadPurchases :many
-- Every purchase row of a lead (any state), read inside the lead's locked tx so the aggregate decides the sale limit
-- and one-purchase-per-company on what it holds.
SELECT id, lead_id, tenant_id, created_by_membership_id, state, pricing_mode, list_price_paisa, amount_paisa,
       failure_code, assign_to_membership_id, purchased_at, requested_at, crm_lead_id, crm_linked_existing, confirmed_at, failed_at, version
FROM   platform.lead_purchases
WHERE  lead_id = $1
ORDER  BY purchased_at ASC, id ASC;

-- name: GetLeadTier :one
-- Per-tier config: default sale limit + base price.
SELECT code, default_sale_limit, base_price_paisa
FROM   platform.lead_tiers
WHERE  code = $1;

-- name: GetLeadPurchase :one
-- One purchase by id with the lead's public facts, read in a company's scope: RLS shows a company its own purchase rows and
-- no other's, and the lead row only while the purchase did not fail (a failed purchase releases the lead: its facts are then NULL).
SELECT lp.id, lp.lead_id, lp.tenant_id, lp.created_by_membership_id, lp.state, lp.pricing_mode, lp.list_price_paisa,
       lp.amount_paisa, lp.failure_code, lp.purchased_at, lp.requested_at, lp.confirmed_at, lp.failed_at, lp.crm_lead_id, lp.crm_linked_existing, lp.version,
       pl.masked_name AS lead_masked_name, pl.city AS lead_city, pl.district AS lead_district, pl.state_geo AS lead_state,
       pl.tier AS lead_tier
FROM   platform.lead_purchases lp
LEFT   JOIN platform.platform_leads pl ON pl.id = lp.lead_id AND lp.state <> 'failed'
WHERE  lp.id = $1;

-- name: GetLeadIDByPurchase :one
-- The lead a purchase is of (platform scope): how a CRM event that names only the purchase finds the lead to link it on.
SELECT lead_id FROM platform.lead_purchases WHERE id = $1;

-- name: CountPendingPurchases :one
-- The company's purchases requested that its account has not answered: each will take one of its allowance and of its day.
-- A charged or declined one is left out, though the lead may not have recorded the answer yet.
SELECT count(*)::bigint
FROM   platform.lead_purchases lp
WHERE  lp.tenant_id = sqlc.arg(tenant_id)::uuid
AND    lp.state = 'pending'
AND    NOT EXISTS (SELECT 1 FROM platform.lead_account_entries e WHERE e.purchase_id = lp.id);

-- name: CountStalledLeadPurchases :one
-- Purchases pending past the cutoff, across every company (platform scope): the leadkart.saga.stalled gauge.
SELECT count(*)::bigint AS stalled FROM platform.lead_purchases
WHERE  state = 'pending' AND requested_at <= sqlc.arg(cutoff)::timestamptz;
