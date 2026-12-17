-- Platform module — marketplace purchase + tier queries. Per ADR 0065 and the purchase saga (ADR 0086).

-- name: InsertLeadPurchase :exec
-- A purchase request: pending, holding a slot, with no amount until the account charges it. One live purchase per
-- company and lead (the partial unique index uq_lp_lead_tenant_live); a failed one does not count.
INSERT INTO platform.lead_purchases (
    id, lead_id, tenant_id, created_by_membership_id, purchased_at, state,
    list_price_paisa, assign_to_membership_id, confirm_in_crm
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9
);

-- name: SettleLeadPurchase :exec
-- The account's answer: confirmed (mode and amount) or failed (the code).
UPDATE platform.lead_purchases SET
    state = $2, pricing_mode = $3, amount_paisa = $4, failure_code = $5, confirmed_at = $6, failed_at = $7
WHERE id = $1;

-- name: ListLeadPurchases :many
-- Every purchase row of a lead (any state), read inside the lead's locked tx so the aggregate decides the sale limit
-- and one-purchase-per-company on what it holds.
SELECT id, lead_id, tenant_id, created_by_membership_id, state, pricing_mode, list_price_paisa, amount_paisa,
       failure_code, assign_to_membership_id, confirm_in_crm, purchased_at, confirmed_at, failed_at
FROM   platform.lead_purchases
WHERE  lead_id = $1
ORDER  BY purchased_at ASC, id ASC;

-- name: GetLeadTier :one
-- Per-tier config: default sale limit + base price.
SELECT code, default_sale_limit, base_price_paisa
FROM   platform.lead_tiers
WHERE  code = $1;

-- name: GetLeadPurchase :one
-- One purchase by id, read in a company's scope: RLS shows a company its own purchase rows and no other's.
SELECT id, lead_id, tenant_id, created_by_membership_id, state, pricing_mode, list_price_paisa, amount_paisa,
       failure_code, assign_to_membership_id, confirm_in_crm, purchased_at, confirmed_at, failed_at
FROM   platform.lead_purchases
WHERE  id = $1;
