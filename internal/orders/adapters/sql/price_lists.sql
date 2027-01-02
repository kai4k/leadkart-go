-- name: InsertPriceList :exec
INSERT INTO orders.price_lists (
    id, tenant_id, name, tier, lead_id, valid_from, valid_to, status, version,
    created_by_membership_id, created_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('name'), sqlc.arg('tier'), sqlc.narg('lead_id'),
    sqlc.arg('valid_from'), sqlc.narg('valid_to'), sqlc.arg('status'), sqlc.arg('version'),
    sqlc.arg('created_by'), sqlc.arg('created_at')
);

-- name: GetPriceList :one
SELECT id, tenant_id, name, tier, lead_id, valid_from, valid_to, status, version,
       created_by_membership_id, created_at, updated_by_membership_id, updated_at
FROM   orders.price_lists
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: LockPriceList :one
SELECT id, tenant_id, name, tier, lead_id, valid_from, valid_to, status, version,
       created_by_membership_id, created_at, updated_by_membership_id, updated_at
FROM   orders.price_lists
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
FOR UPDATE;

-- name: UpdatePriceList :exec
UPDATE orders.price_lists
SET    name = sqlc.arg('name'), valid_from = sqlc.arg('valid_from'), valid_to = sqlc.narg('valid_to'),
       status = sqlc.arg('status'), version = sqlc.arg('version'),
       updated_by_membership_id = sqlc.narg('updated_by'), updated_at = sqlc.narg('updated_at')
WHERE  tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListPriceListsPage :many
SELECT id, tenant_id, name, tier, lead_id, valid_from, valid_to, status, version,
       created_by_membership_id, created_at, updated_by_membership_id, updated_at
FROM   orders.price_lists
WHERE  tenant_id = sqlc.arg('tenant_id')
  AND  (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
  AND  (sqlc.arg('tier')::text = '' OR tier = sqlc.arg('tier')::text)
  -- a restricted caller sees the tier lists and the lists of the customers in their scope
  AND  (NOT sqlc.arg('restricted')::bool OR lead_id IS NULL OR lead_id = ANY (sqlc.arg('lead_ids')::uuid[]))
ORDER BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: UpsertPriceListItems :exec
INSERT INTO orders.price_list_items (tenant_id, price_list_id, product_id, sku, product_name, rate_paise)
SELECT sqlc.arg('tenant_id')::uuid, sqlc.arg('price_list_id')::uuid,
       unnest(sqlc.arg('product_ids')::uuid[]), unnest(sqlc.arg('skus')::text[]),
       unnest(sqlc.arg('product_names')::text[]), unnest(sqlc.arg('rates_paise')::bigint[])
ON CONFLICT (tenant_id, price_list_id, product_id) DO UPDATE SET
    sku = EXCLUDED.sku,
    product_name = EXCLUDED.product_name,
    rate_paise = EXCLUDED.rate_paise;

-- name: ListPriceListItems :many
SELECT product_id, sku, product_name, rate_paise FROM orders.price_list_items
WHERE  tenant_id = sqlc.arg('tenant_id') AND price_list_id = sqlc.arg('price_list_id') AND rate_paise > 0
ORDER BY sku, product_id;

-- name: CustomerPriceTier :one
SELECT COALESCE((
    SELECT a.price_tier FROM orders.customer_accounts a
    WHERE  a.tenant_id = sqlc.arg('tenant_id') AND a.customer_lead_id = sqlc.arg('customer_lead_id')
), 'ptr')::text AS price_tier;

-- name: ListRatesInForce :many
-- The rates for some products on one day from the party's list and the customer's tier list. The
-- party rows come first, so the first row of a product is the one that prices it.
SELECT i.product_id, i.price_list_id, i.rate_paise
FROM   orders.price_lists l
JOIN   orders.price_list_items i ON i.tenant_id = l.tenant_id AND i.price_list_id = l.id
WHERE  l.tenant_id = sqlc.arg('tenant_id')
  AND  l.status = 'active'
  AND  l.valid_from <= sqlc.arg('on_day')::date AND (l.valid_to IS NULL OR l.valid_to >= sqlc.arg('on_day')::date)
  AND  (l.lead_id = sqlc.arg('lead_id')::uuid OR l.tier = sqlc.arg('tier')::text)
  AND  i.product_id = ANY (sqlc.arg('product_ids')::uuid[]) AND i.rate_paise > 0
ORDER BY (l.tier = 'party') DESC, i.product_id;
