-- Purchases attached to the lead that already held their number (marketplace 13c). Append-only.

-- name: InsertLeadPurchaseLink :exec
INSERT INTO crm.lead_purchase_links (purchase_id, tenant_id, lead_id, platform_lead_id, linked_at)
VALUES ($1, $2, $3, $4, $5);

-- name: GetLeadIDByPurchaseLink :one
-- The lead a purchase was attached to; no row when the purchase became a lead of its own or is unknown.
SELECT lead_id FROM crm.lead_purchase_links WHERE purchase_id = $1;
