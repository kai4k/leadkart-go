-- Product queries — inventory.products is tenant-scoped + RLS-FORCE.
-- All reads/writes run under TxScopeTenant — the `app.tenant_id` GUC
-- is bound by pgxpool's AfterAcquire, then Postgres RLS does the
-- filter. Cross-tenant access surfaces as "row missing" (ErrNotFound).

-- name: InsertProduct :exec
INSERT INTO inventory.products (
    id, tenant_id, sku, name, dosage_form, pack_size, hsn_code,
    gst_rate_bps, manufacturer, is_active, created_at, updated_at,
    reorder_level, expiry_alert_threshold_days, product_category,
    gst_rate_id, default_sale_rate_paise, generic_name, composition, storage_condition, drug_schedule_class_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7,
    $8, $9, $10, $11, $12,
    $13, $14, $15,
    $16, $17, $18, $19, $20, $21
);

-- name: GetProductSkuHolderActive :many
-- Whether the product holding this SKU in the tenant is active. A SKU is unique over EVERY product,
-- inactive ones included (old invoices print it), so the create path tells the two cases apart.
SELECT is_active
FROM   inventory.products
WHERE  tenant_id = $1
  AND  sku       = $2
LIMIT  1;

-- name: GetProductByID :one
-- Column order MUST match the inventory.products table column order so sqlc
-- returns the db.InventoryProduct model (not a custom row).
SELECT id, tenant_id, sku, name, dosage_form, pack_size, hsn_code,
       gst_rate_bps, manufacturer, is_active,
       created_at, updated_at,
       created_by_membership_id, reorder_level, expiry_alert_threshold_days,
       product_category,
       gst_rate_id, default_sale_rate_paise, generic_name, composition, storage_condition, drug_schedule_class_id
FROM   inventory.products
WHERE  id = $1;

-- name: UpdateProduct :exec
-- General-purpose update covering the Product.Update mutator and the activate / deactivate
-- transitions.
-- The aggregate persists ALL its current state on every write; the
-- repo doesn't try to compute a partial UPDATE.
UPDATE inventory.products
SET    name                        = $2,
       gst_rate_bps                = $3,
       manufacturer                = $4,
       is_active                   = $5,
       updated_at                  = $6,
       reorder_level               = $7,
       expiry_alert_threshold_days = $8,
       product_category            = $9,
       gst_rate_id                 = $10,
       default_sale_rate_paise     = $11,
       generic_name                = $12,
       composition                 = $13,
       storage_condition           = $14,
       drug_schedule_class_id      = $15
WHERE  id = $1;

-- name: ListProductsByTenantPage :many
-- Cursor-paginated list per ADR 0038. Keyset on (created_at, id) DESC.
-- The cursor's `$2` = sort_value (created_at), `$3` = id; first page
-- supplies (clock-max-future, max-uuid) so the predicate matches everything.
-- $4 = active_only flag. $5 = search predicate (empty = no filter).
-- $6 = page_size + 1 (peek-one-extra per pagination.BuildPage).
SELECT id, tenant_id, sku, name, dosage_form, pack_size, hsn_code,
       gst_rate_bps, manufacturer, is_active,
       created_at, updated_at,
       created_by_membership_id, reorder_level, expiry_alert_threshold_days,
       product_category,
       gst_rate_id, default_sale_rate_paise, generic_name, composition, storage_condition, drug_schedule_class_id
FROM   inventory.products
WHERE  tenant_id = $1
AND    (NOT sqlc.arg(active_only)::boolean OR is_active = true)
AND    (
        sqlc.arg(search)::text = ''
        OR (lower(sku) || ' ' || lower(name)) ILIKE '%' || lower(sqlc.arg(search)) || '%'
       )
AND    (created_at, id) < (sqlc.arg(cursor_created_at)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('limit');

-- name: GetProductStockByID :one
-- Read model for the product detail: the product row plus its stock buckets,
-- in ONE statement (no per-product follow-up read). min_sellable is the ONE
-- expiry bound (common/expiry.MinSellableExpiry): a batch is sellable exactly
-- when expiry_date >= min_sellable. The buckets sum to on-hand:
-- reserved + available + unsellable + quarantined. earliest_expiry is the
-- soonest expiry among SELLABLE batches that hold stock; NULL when none does.
-- RLS scopes both tables to the caller's tenant.
SELECT p.id, p.tenant_id, p.sku, p.name, p.dosage_form, p.pack_size, p.hsn_code,
       p.gst_rate_bps, p.manufacturer, p.is_active, p.created_at, p.updated_at,
       p.reorder_level, p.expiry_alert_threshold_days, p.product_category,
       p.gst_rate_id, p.default_sale_rate_paise, p.generic_name, p.composition, p.storage_condition, p.drug_schedule_class_id,
       COALESCE(s.stock_on_hand, 0)::bigint     AS stock_on_hand,
       COALESCE(s.stock_reserved, 0)::bigint    AS stock_reserved,
       COALESCE(s.stock_quarantined, 0)::bigint AS stock_quarantined,
       COALESCE(s.stock_available, 0)::bigint   AS stock_available,
       COALESCE(s.stock_unsellable, 0)::bigint  AS stock_unsellable,
       s.earliest_expiry::date                  AS earliest_expiry
FROM   inventory.products p
LEFT   JOIN LATERAL (
           SELECT SUM(b.quantity_on_hand)    AS stock_on_hand,
                  SUM(b.quantity_reserved)   AS stock_reserved,
                  SUM(b.quantity_quarantined) AS stock_quarantined,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date
                           THEN b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined ELSE 0 END) AS stock_available,
                  SUM(CASE WHEN b.expiry_date <  sqlc.arg('min_sellable')::date
                           THEN b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined ELSE 0 END) AS stock_unsellable,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date
                           THEN b.quantity_on_hand - b.quantity_quarantined ELSE 0 END) AS stock_sellable,
                  MIN(b.expiry_date) FILTER (WHERE b.expiry_date >= sqlc.arg('min_sellable')::date
                                              AND  b.quantity_on_hand - b.quantity_quarantined > 0) AS earliest_expiry
           FROM   inventory.batches b
           WHERE  b.product_id = p.id
           AND    b.tenant_id  = p.tenant_id
       ) s ON true
WHERE  p.id = sqlc.arg('id');

-- name: ListProductStockPage :many
-- Read model for the product list: one statement returns the page WITH each
-- product's stock totals (same definitions as GetProductStockByID), so the
-- list never issues a query per row. Keyset on (created_at, id) DESC per
-- ADR 0038, as ListProductsByTenantPage.
--
-- Filters (each one is off at its neutral value):
--   include_active /     which statuses to keep (lifecycle.StatusFilter: active = (true,false),
--   include_inactive     inactive = (false,true), all = (true,true))
--   search               ''   substring of "sku name", case-insensitive
--   category             ''   exact product_category, case-insensitive
--   dosage_form          ''   exact, case-insensitive
--   manufacturer         ''   exact, case-insensitive
--   low_stock            false; true = reorder_level > 0 AND sellable stock <
--                        reorder_level (the reorder scan's rule)
--   quarantined          false; true = at least one batch with units set apart
--                        (quantity_quarantined > 0), found through the partial index
--                        idx_batches_tenant_quarantined (C-7)
--   expiring_filter      false; true = a sellable batch with stock whose LAST
--                        SELLABLE DAY is on or before the window's end:
--                        expiry_date <= expiring_upper
--                        (common/expiry.LatestExpiryBy(today + n days, N))
--
-- min_sellable is the ONE expiry bound (common/expiry.MinSellableExpiry): a
-- batch is sellable exactly when expiry_date >= min_sellable. The buckets sum
-- to on-hand: reserved + available + unsellable + quarantined.
SELECT p.id, p.tenant_id, p.sku, p.name, p.dosage_form, p.pack_size, p.hsn_code,
       p.gst_rate_bps, p.manufacturer, p.is_active, p.created_at, p.updated_at,
       p.reorder_level, p.expiry_alert_threshold_days, p.product_category,
       p.gst_rate_id, p.default_sale_rate_paise, p.generic_name, p.composition, p.storage_condition, p.drug_schedule_class_id,
       COALESCE(s.stock_on_hand, 0)::bigint     AS stock_on_hand,
       COALESCE(s.stock_reserved, 0)::bigint    AS stock_reserved,
       COALESCE(s.stock_quarantined, 0)::bigint AS stock_quarantined,
       COALESCE(s.stock_available, 0)::bigint   AS stock_available,
       COALESCE(s.stock_unsellable, 0)::bigint  AS stock_unsellable,
       s.earliest_expiry::date                  AS earliest_expiry
FROM   inventory.products p
LEFT   JOIN LATERAL (
           SELECT SUM(b.quantity_on_hand)    AS stock_on_hand,
                  SUM(b.quantity_reserved)   AS stock_reserved,
                  SUM(b.quantity_quarantined) AS stock_quarantined,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date
                           THEN b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined ELSE 0 END) AS stock_available,
                  SUM(CASE WHEN b.expiry_date <  sqlc.arg('min_sellable')::date
                           THEN b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined ELSE 0 END) AS stock_unsellable,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date
                           THEN b.quantity_on_hand - b.quantity_quarantined ELSE 0 END) AS stock_sellable,
                  MIN(b.expiry_date) FILTER (WHERE b.expiry_date >= sqlc.arg('min_sellable')::date
                                              AND  b.quantity_on_hand - b.quantity_quarantined > 0) AS earliest_expiry
           FROM   inventory.batches b
           WHERE  b.product_id = p.id
           AND    b.tenant_id  = p.tenant_id
       ) s ON true
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    (
        (sqlc.arg('include_active')::boolean AND p.is_active)
        OR (sqlc.arg('include_inactive')::boolean AND NOT p.is_active)
       )
AND    (
        sqlc.arg('search')::text = ''
        OR (lower(p.sku) || ' ' || lower(p.name)) ILIKE '%' || lower(sqlc.arg('search')) || '%'
       )
AND    (sqlc.arg('category')::text = '' OR lower(p.product_category) = lower(sqlc.arg('category')))
AND    (sqlc.arg('dosage_form')::text = '' OR lower(p.dosage_form) = lower(sqlc.arg('dosage_form')))
AND    (sqlc.arg('manufacturer')::text = '' OR lower(p.manufacturer) = lower(sqlc.arg('manufacturer')))
AND    (
        NOT sqlc.arg('low_stock')::boolean
        OR (p.reorder_level > 0 AND COALESCE(s.stock_sellable, 0) < p.reorder_level)
       )
AND    (
        NOT sqlc.arg('expiring_filter')::boolean
        OR s.earliest_expiry <= sqlc.arg('expiring_upper')::date
       )
AND    (
        NOT sqlc.arg('quarantined')::boolean
        OR EXISTS (SELECT 1 FROM inventory.batches qb
                   WHERE  qb.tenant_id = p.tenant_id AND qb.product_id = p.id AND qb.quantity_quarantined > 0)
       )
AND    (p.created_at, p.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY p.created_at DESC, p.id DESC
LIMIT  sqlc.arg('limit');

-- name: ListProductPrices :many
-- What the product master says each product sells for, for Orders' quotation pricing (price
-- integrity: a quotation line's prices come from here, never from the caller). One statement for
-- the whole quote. mrp_paise is the LOWEST printed MRP among the product's sellable batches — the
-- batches FEFO may allocate: free units (on hand less reserved less quarantined) and an expiry on
-- or after min_sellable, the one expiry bound (common/expiry.MinSellableExpiry) — so a rate that
-- passes "sale <= MRP" here is at most the MRP of any pack that can ship (DPCO). 0 when the product
-- has no sellable batch. The lateral is one product's batches through idx_batches_product
-- (product_id, then expiry_date bounded below by min_sellable); MIN needs no order.
SELECT p.id, p.sku, p.name, p.is_active, p.gst_rate_bps, p.default_sale_rate_paise,
       COALESCE(b.mrp_paise, 0)::bigint AS mrp_paise, p.hsn_code
FROM   inventory.products p
LEFT   JOIN LATERAL (
           SELECT min(sb.mrp_paise) AS mrp_paise
           FROM   inventory.batches sb
           WHERE  sb.tenant_id   = p.tenant_id
           AND    sb.product_id  = p.id
           AND    sb.expiry_date >= sqlc.arg('min_sellable')::date
           AND    sb.quantity_on_hand - sb.quantity_reserved - sb.quantity_quarantined > 0
       ) b ON true
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    p.id = ANY(sqlc.arg('ids')::uuid[]);

-- name: CountProductsWithScheduleClass :one
-- How many products carry a drug schedule class (any class). The company
-- settings module asks before it lets the schedule mode go to off.
SELECT count(*)::bigint
FROM   inventory.products
WHERE  tenant_id = $1
AND    drug_schedule_class_id IS NOT NULL;

-- name: CountProductsByStatus :one
-- The product list's status chips: how many products the tenant has per status, whatever the
-- list's filter is. One grouped read.
SELECT (count(*) FILTER (WHERE is_active))::bigint     AS active,
       (count(*) FILTER (WHERE NOT is_active))::bigint AS inactive
FROM   inventory.products
WHERE  tenant_id = $1;
