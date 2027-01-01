-- Product queries — inventory.products is tenant-scoped + RLS-FORCE.
-- All reads/writes run under TxScopeTenant — the `app.tenant_id` GUC
-- is bound by pgxpool's AfterAcquire, then Postgres RLS does the
-- filter. Cross-tenant access surfaces as "row missing" (ErrNotFound).

-- name: InsertProduct :exec
INSERT INTO inventory.products (
    id, tenant_id, sku, name, dosage_form, pack_size, hsn_code,
    gst_rate_bps, manufacturer, is_active, created_at, updated_at,
    reorder_level, expiry_alert_threshold_days, product_category,
    gst_rate_id, default_sale_rate_paise, generic_name, composition, storage_condition, drug_schedule_class_id,
    own_brand, created_by_membership_id, operator_person_id, import_id, source_key
) VALUES (
    $1, $2, $3, $4, $5, $6, $7,
    $8, $9, $10, $11, $12,
    $13, $14, $15,
    $16, $17, $18, $19, $20, $21,
    $22, $23, $24, $25, $26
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
       gst_rate_id, default_sale_rate_paise, generic_name, composition, storage_condition, drug_schedule_class_id,
       own_brand, operator_person_id,
       import_id, source_key, pending_maker_key, name_key
FROM   inventory.products
WHERE  id = $1;

-- name: UpdateProduct :exec
-- General-purpose update covering the Product.Update and Product.Fill mutators and the activate /
-- deactivate transitions. dosage_form, pack_size and hsn_code go from NULL to a value (Product.Fill)
-- or are changed by Product.Correct; the aggregate writes its whole state.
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
       drug_schedule_class_id      = $15,
       dosage_form                 = sqlc.narg(dosage_form),
       pack_size                   = sqlc.narg(pack_size),
       hsn_code                    = sqlc.narg(hsn_code),
       pending_maker_key           = sqlc.narg(pending_maker_key),
       own_brand                   = sqlc.narg(own_brand)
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
       gst_rate_id, default_sale_rate_paise, generic_name, composition, storage_condition, drug_schedule_class_id,
       own_brand, operator_person_id,
       import_id, source_key, pending_maker_key, name_key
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
-- when expiry_date >= min_sellable and it has an MRP and a batch number; a batch without an expiry, an
-- MRP or a batch number (an imported batch) is never sellable (FEFO leaves it out), so its free units are unsellable. The buckets sum to on-hand:
-- reserved + available + unsellable + quarantined. earliest_expiry is the
-- soonest expiry among SELLABLE batches that hold stock; NULL when none does.
-- RLS scopes both tables to the caller's tenant.
SELECT p.id, p.tenant_id, p.sku, p.name, p.dosage_form, p.pack_size, p.hsn_code,
       p.gst_rate_bps, p.manufacturer, p.is_active, p.created_at, p.updated_at,
       p.reorder_level, p.expiry_alert_threshold_days, p.product_category,
       p.gst_rate_id, p.default_sale_rate_paise, p.generic_name, p.composition, p.storage_condition, p.drug_schedule_class_id,
       p.own_brand,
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
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL
                           THEN b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined ELSE 0 END) AS stock_available,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL THEN 0
                           ELSE b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined END) AS stock_unsellable,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL
                           THEN b.quantity_on_hand - b.quantity_quarantined ELSE 0 END) AS stock_sellable,
                  MIN(b.expiry_date) FILTER (WHERE b.expiry_date >= sqlc.arg('min_sellable')::date
                                              AND  b.mrp_paise IS NOT NULL
                                              AND  b.batch_number IS NOT NULL AND b.blocked_at IS NULL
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
--   categories           NULL one of the lower-cased product_category values
--   dosage_forms         NULL one of the lower-cased values
--   manufacturers        NULL one of the lower-cased values
--   schedule_ids         NULL one of the drug schedule list entries
--   gst_rate_ids         NULL one of the GST rate list entries
--   hsn_prefix           ''   the start of hsn_code (digits)
--   out_of_stock         false; true = no sellable stock
--   own_brand            false; true = the company's own brand
--   low_stock            false; true = reorder_level > 0 AND sellable stock <
--                        reorder_level (the reorder scan's rule)
--   quarantined          false; true = at least one batch with units set apart
--                        (quantity_quarantined > 0), found through the partial index
--                        idx_batches_tenant_quarantined (C-7)
--   missing              ''   a gap (completeness): a product field missing (dosage_form,
--                        pack_size, hsn_code, gst_rate, drug_schedule), or batch.<field>: the
--                        product has a batch missing it (batch.batch_number, batch.expiry_date, batch.mrp,
--                        batch.purchase_price, batch.manufacturer_name,
--                        batch.manufacturing_licence_number). The port refuses any other value.
--   expiring_filter      false; true = a sellable batch with stock whose LAST
--                        SELLABLE DAY is on or before the window's end:
--                        expiry_date <= expiring_upper
--                        (common/expiry.LatestExpiryBy(today + n days, N))
--
-- min_sellable is the ONE expiry bound (common/expiry.MinSellableExpiry): a
-- batch is sellable exactly when expiry_date >= min_sellable and it has an MRP and a batch number (an
-- imported batch without one is never: FEFO leaves it out, preflight M12; its free units are
-- unsellable). The
-- buckets sum to on-hand: reserved + available + unsellable + quarantined.
SELECT p.id, p.tenant_id, p.sku, p.name, p.dosage_form, p.pack_size, p.hsn_code,
       p.gst_rate_bps, p.manufacturer, p.is_active, p.created_at, p.updated_at,
       p.reorder_level, p.expiry_alert_threshold_days, p.product_category,
       p.gst_rate_id, p.default_sale_rate_paise, p.generic_name, p.composition, p.storage_condition, p.drug_schedule_class_id,
       p.own_brand,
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
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL
                           THEN b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined ELSE 0 END) AS stock_available,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL THEN 0
                           ELSE b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined END) AS stock_unsellable,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL
                           THEN b.quantity_on_hand - b.quantity_quarantined ELSE 0 END) AS stock_sellable,
                  MIN(b.expiry_date) FILTER (WHERE b.expiry_date >= sqlc.arg('min_sellable')::date
                                              AND  b.mrp_paise IS NOT NULL
                                              AND  b.batch_number IS NOT NULL AND b.blocked_at IS NULL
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
AND    (sqlc.narg('categories')::text[] IS NULL OR lower(p.product_category) = ANY(sqlc.narg('categories')::text[]))
AND    (sqlc.narg('dosage_forms')::text[] IS NULL OR lower(p.dosage_form) = ANY(sqlc.narg('dosage_forms')::text[]))
AND    (sqlc.narg('manufacturers')::text[] IS NULL OR lower(p.manufacturer) = ANY(sqlc.narg('manufacturers')::text[]))
AND    (sqlc.narg('schedule_ids')::uuid[] IS NULL OR p.drug_schedule_class_id = ANY(sqlc.narg('schedule_ids')::uuid[]))
AND    (sqlc.narg('gst_rate_ids')::uuid[] IS NULL OR p.gst_rate_id = ANY(sqlc.narg('gst_rate_ids')::uuid[]))
AND    (sqlc.arg('hsn_prefix')::text = '' OR p.hsn_code LIKE sqlc.arg('hsn_prefix')::text || '%')
AND    (NOT sqlc.arg('out_of_stock')::boolean OR COALESCE(s.stock_sellable, 0) = 0)
AND    (NOT sqlc.arg('own_brand')::boolean OR p.own_brand IS TRUE)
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
AND    CASE sqlc.arg('missing')::text
           WHEN ''              THEN true
           WHEN 'dosage_form'   THEN p.dosage_form IS NULL
           WHEN 'pack_size'     THEN p.pack_size IS NULL
           WHEN 'hsn_code'      THEN p.hsn_code IS NULL
           WHEN 'gst_rate'      THEN p.gst_rate_bps IS NULL
           WHEN 'drug_schedule' THEN p.drug_schedule_class_id IS NULL
           ELSE EXISTS (
               SELECT 1 FROM inventory.batches mb
               WHERE  mb.tenant_id = p.tenant_id AND mb.product_id = p.id
               AND    CASE sqlc.arg('missing')::text
                          WHEN 'batch.batch_number'                 THEN mb.batch_number IS NULL
                          WHEN 'batch.expiry_date'                  THEN mb.expiry_date IS NULL
                          WHEN 'batch.mrp'                          THEN mb.mrp_paise IS NULL
                          WHEN 'batch.purchase_price'               THEN mb.purchase_price_paise IS NULL
                          WHEN 'batch.manufacturer_name'            THEN mb.manufacturer_name IS NULL
                          WHEN 'batch.manufacturing_licence_number' THEN mb.manufacturing_licence_number IS NULL
                          WHEN 'batch.opening_stock'                THEN mb.opening_stock_pending IS NOT NULL
                          ELSE false
                      END)
       END
AND    (p.created_at, p.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY p.created_at DESC, p.id DESC
LIMIT  sqlc.arg('limit');

-- name: CountProductsCapped :one
-- The matches of the product list's filters (ListProductStockPage's), counted up to row_cap for its export (ADR 0094).
SELECT count(*) FROM (
SELECT 1
FROM   inventory.products p
LEFT   JOIN LATERAL (
           SELECT SUM(b.quantity_on_hand)    AS stock_on_hand,
                  SUM(b.quantity_reserved)   AS stock_reserved,
                  SUM(b.quantity_quarantined) AS stock_quarantined,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL
                           THEN b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined ELSE 0 END) AS stock_available,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL THEN 0
                           ELSE b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined END) AS stock_unsellable,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL
                           THEN b.quantity_on_hand - b.quantity_quarantined ELSE 0 END) AS stock_sellable,
                  MIN(b.expiry_date) FILTER (WHERE b.expiry_date >= sqlc.arg('min_sellable')::date
                                              AND  b.mrp_paise IS NOT NULL
                                              AND  b.batch_number IS NOT NULL AND b.blocked_at IS NULL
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
AND    (sqlc.narg('categories')::text[] IS NULL OR lower(p.product_category) = ANY(sqlc.narg('categories')::text[]))
AND    (sqlc.narg('dosage_forms')::text[] IS NULL OR lower(p.dosage_form) = ANY(sqlc.narg('dosage_forms')::text[]))
AND    (sqlc.narg('manufacturers')::text[] IS NULL OR lower(p.manufacturer) = ANY(sqlc.narg('manufacturers')::text[]))
AND    (sqlc.narg('schedule_ids')::uuid[] IS NULL OR p.drug_schedule_class_id = ANY(sqlc.narg('schedule_ids')::uuid[]))
AND    (sqlc.narg('gst_rate_ids')::uuid[] IS NULL OR p.gst_rate_id = ANY(sqlc.narg('gst_rate_ids')::uuid[]))
AND    (sqlc.arg('hsn_prefix')::text = '' OR p.hsn_code LIKE sqlc.arg('hsn_prefix')::text || '%')
AND    (NOT sqlc.arg('out_of_stock')::boolean OR COALESCE(s.stock_sellable, 0) = 0)
AND    (NOT sqlc.arg('own_brand')::boolean OR p.own_brand IS TRUE)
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
AND    CASE sqlc.arg('missing')::text
           WHEN ''              THEN true
           WHEN 'dosage_form'   THEN p.dosage_form IS NULL
           WHEN 'pack_size'     THEN p.pack_size IS NULL
           WHEN 'hsn_code'      THEN p.hsn_code IS NULL
           WHEN 'gst_rate'      THEN p.gst_rate_bps IS NULL
           WHEN 'drug_schedule' THEN p.drug_schedule_class_id IS NULL
           ELSE EXISTS (
               SELECT 1 FROM inventory.batches mb
               WHERE  mb.tenant_id = p.tenant_id AND mb.product_id = p.id
               AND    CASE sqlc.arg('missing')::text
                          WHEN 'batch.batch_number'                 THEN mb.batch_number IS NULL
                          WHEN 'batch.expiry_date'                  THEN mb.expiry_date IS NULL
                          WHEN 'batch.mrp'                          THEN mb.mrp_paise IS NULL
                          WHEN 'batch.purchase_price'               THEN mb.purchase_price_paise IS NULL
                          WHEN 'batch.manufacturer_name'            THEN mb.manufacturer_name IS NULL
                          WHEN 'batch.manufacturing_licence_number' THEN mb.manufacturing_licence_number IS NULL
                          WHEN 'batch.opening_stock'                THEN mb.opening_stock_pending IS NOT NULL
                          ELSE false
                      END)
       END
LIMIT  sqlc.arg('row_cap')::int) capped;

-- name: ListProductPrices :many
-- What the product master says each product sells for, for Orders' quotation pricing (price
-- integrity: a quotation line's prices come from here, never from the caller). One statement for
-- the whole quote. mrp_paise is the LOWEST printed MRP among the product's sellable batches — the
-- batches FEFO may allocate: free units (on hand less reserved less quarantined), a batch number and an expiry on
-- or after min_sellable, the one expiry bound (common/expiry.MinSellableExpiry) — so a rate that
-- passes "sale <= MRP" here is at most the MRP of any pack that can ship (DPCO). 0 when the product
-- has no sellable batch, or none of them carries an MRP (an imported batch); mrp_missing is the
-- second case (Ruling 9: such a product is not quoted), and no_mrp_batch_id / no_mrp_batch_number then
-- name a sellable batch to fill (the MRP is filled on the batch): the one with the lowest id, the
-- oldest (UUIDv7). MIN over the id text (36 characters, byte order) with the number appended keeps
-- the pair together without a sort. The lateral is one product's batches through idx_batches_product
-- (product_id, then expiry_date bounded below by min_sellable); MIN and COUNT need no order.
--
-- Every read is keyed by the quote, never by the company, so its cost is the quote's, whatever the
-- company's size: the products are the quote's ids, one product key probe each (ListProductFacts), and the
-- batches are found by product alone (a custom plan once ANDed each product's batches with
-- idx_inventory_batches_tenant_expiry, the company's sellable batches, through `sb.tenant_id = p.tenant_id`):
-- fk_batches_product_same_tenant makes every batch of the product the product's company's. Row
-- security still confines both reads. One row per id the company has (the caller sends distinct ids;
-- a repeated id would answer twice).
SELECT p.id, p.sku, p.name, p.is_active, p.gst_rate_bps, p.default_sale_rate_paise,
       COALESCE(b.mrp_paise, 0)::bigint AS mrp_paise,
       (b.sellable > 0 AND b.mrp_paise IS NULL)::boolean AS mrp_missing,
       COALESCE(left(b.no_mrp_batch, 36), '')::text AS no_mrp_batch_id,
       COALESCE(substr(b.no_mrp_batch, 37), '')::text AS no_mrp_batch_number,
       p.hsn_code, p.drug_schedule_class_id
FROM   unnest(sqlc.arg('ids')::uuid[]) AS x(id)
CROSS  JOIN LATERAL (
           SELECT pr.id, pr.tenant_id, pr.sku, pr.name, pr.is_active, pr.gst_rate_bps, pr.default_sale_rate_paise, pr.hsn_code, pr.drug_schedule_class_id
           FROM   inventory.products pr
           WHERE  pr.id = x.id
           LIMIT  1
       ) p
LEFT   JOIN LATERAL (
           SELECT min(sb.mrp_paise) AS mrp_paise, count(*) AS sellable,
                  min((sb.id::text || sb.batch_number) COLLATE "C") FILTER (WHERE sb.mrp_paise IS NULL) AS no_mrp_batch
           FROM   inventory.batches sb
           WHERE  sb.product_id  = p.id
           AND    sb.expiry_date >= sqlc.arg('min_sellable')::date
           AND    sb.quantity_on_hand - sb.quantity_reserved - sb.quantity_quarantined > 0
           AND    sb.batch_number IS NOT NULL AND sb.blocked_at IS NULL
       ) b ON true
WHERE  p.tenant_id = sqlc.arg('tenant_id')::uuid;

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

-- name: InsertProducts :exec
-- The workbook importer's products (product.NewImported): one multi-row statement for a chunk of ONE
-- tenant. INSERT ... SELECT FROM unnest, never COPY: COPY FROM is refused on a table with
-- row-level security, and products has FORCE RLS (ADR 0080). An imported product carries no
-- events and no alert level: reorder_level, generic_name and storage_condition take their defaults.
-- A missing optional value travels as the array's neutral element and is stored NULL: '' for
-- the texts, -1 for the rate, '' for own_brand (else 'true' or 'false'), NULL for the uuids (the
-- author not set: exactly one of created_by_membership_id and operator_person_id is, ADR 0080).
-- uq_products_tenant_sku refuses a SKU the company already has.
INSERT INTO inventory.products (
    id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, gst_rate_id,
    manufacturer, is_active, own_brand, product_category, expiry_alert_threshold_days,
    default_sale_rate_paise, composition, drug_schedule_class_id, created_by_membership_id, operator_person_id,
    import_id, source_key, pending_maker_key, created_at, updated_at
)
SELECT u.id, sqlc.arg(tenant_id)::uuid, u.sku, u.name, NULLIF(u.dosage_form, ''), NULLIF(u.pack_size, ''),
       NULLIF(u.hsn_code, ''), NULLIF(u.gst_rate_bps, -1), u.gst_rate_id,
       u.manufacturer, u.is_active, NULLIF(u.own_brand, '')::boolean, u.product_category, u.expiry_alert_threshold_days,
       u.default_sale_rate_paise, u.composition, u.drug_schedule_class_id, u.created_by_membership_id, u.operator_person_id,
       u.import_id, NULLIF(u.source_key, ''), NULLIF(u.pending_maker_key, ''), u.created_at, u.created_at
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(skus)::text[]) AS sku,
               unnest(sqlc.arg(names)::text[]) AS name,
               unnest(sqlc.arg(dosage_forms)::text[]) AS dosage_form,
               unnest(sqlc.arg(pack_sizes)::text[]) AS pack_size,
               unnest(sqlc.arg(hsn_codes)::text[]) AS hsn_code,
               unnest(sqlc.arg(gst_rate_bps)::int[]) AS gst_rate_bps,
               unnest(sqlc.arg(gst_rate_ids)::uuid[]) AS gst_rate_id,
               unnest(sqlc.arg(manufacturers)::text[]) AS manufacturer,
               unnest(sqlc.arg(is_active)::boolean[]) AS is_active,
               unnest(sqlc.arg(own_brands)::text[]) AS own_brand,
               unnest(sqlc.arg(product_categories)::text[]) AS product_category,
               unnest(sqlc.arg(expiry_alert_threshold_days)::int[]) AS expiry_alert_threshold_days,
               unnest(sqlc.arg(default_sale_rate_paise)::bigint[]) AS default_sale_rate_paise,
               unnest(sqlc.arg(compositions)::text[]) AS composition,
               unnest(sqlc.arg(drug_schedule_class_ids)::uuid[]) AS drug_schedule_class_id,
               unnest(sqlc.arg(created_by_membership_ids)::uuid[]) AS created_by_membership_id,
               unnest(sqlc.arg(operator_person_ids)::uuid[]) AS operator_person_id,
               unnest(sqlc.arg(import_ids)::uuid[]) AS import_id,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key,
               unnest(sqlc.arg(pending_maker_keys)::text[]) AS pending_maker_key,
               unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at) AS u;

-- name: ListProductIDsBySKUs :many
-- The products (active or inactive: a SKU never frees up) holding one of the SKUs asked: an import
-- names the record a row's SKU clashes with (rule 4). Bounded by the SKUs asked (one chunk's rows);
-- served by uq_products_tenant_sku.
SELECT id, sku
FROM   inventory.products
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
AND    sku = ANY(sqlc.arg(skus)::text[]);

-- name: ListProductIDsBySourceKeys :many
-- The products landed from one of the source keys asked (an import's own claim on the record,
-- design 2026-12-12 section 4.2.1): the record and the import that landed it. Bounded by the keys
-- asked (one chunk's rows); served by uq_products_source_key.
SELECT id, source_key, import_id
FROM   inventory.products
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
AND    source_key = ANY(sqlc.arg(source_keys)::text[]);

-- name: ListProductCategoryGstDefaults :many
-- The platform reference table of product categories (BRD Appendix C.5), in category order: the
-- product form's category options. shared.* has no RLS and no tenant (read-only reference data).
SELECT category, default_gst_rate_bps
FROM   shared.product_category_gst_defaults
ORDER  BY category;

-- name: ListProductFacts :many
-- What other modules ask of a set of products: name, HSN, whether the GST rate is set, active. Driven by the
-- ids, one product key probe each, so the company's catalogue is never scanned.
--
-- The product key probe is the module's one shape for "the product a row or an asked id names" (this
-- statement, ListProductPrices; HomeStockExpiry, HomeStockHeld and HomeProductNames in inventory_home_figures.sql):
--
--     FROM   <the asked ids or the driving rows> x
--     CROSS  JOIN LATERAL (
--                SELECT pr.… FROM inventory.products pr WHERE pr.id = x.<product id> LIMIT 1
--            ) p
--     WHERE  p.tenant_id = sqlc.arg('tenant_id')::uuid
--
-- The probe fixes only the product's id (LIMIT 1 is exact: id is the key); the company check sits
-- outside it. The LIMIT keeps the planner from flattening the probe into a join it may lead from the
-- company's products, and from pushing the company check into the probe, where a company-led index
-- could serve it. Both matter because the planner prices `tenant_id = <a parameter or an outer
-- column>` at 1 / n_distinct(tenant_id) of the table: beside a long tail of small companies (what a
-- SaaS table holds) that is a few rows, far below a real company, and a company-led index then looks
-- as cheap as the key and reads the whole company (with the company check inside the probe, a tail of
-- one-product companies served it from idx_products_tenant_created_keyset, lane HS). The `::uuid` lets
-- sqlc type the argument without resolving the lateral's alias, which it cannot after an unnest().
-- Gated by TestProductKeyProbes_HoldTheKeyBesideOneProductCompanies (this statement and
-- ListProductPrices) and TestHomeFacts_Statements_UseTheirOwnIndex.
SELECT p.id, p.name, p.hsn_code, p.gst_rate_bps, p.is_active
FROM   unnest(sqlc.arg('ids')::uuid[]) AS x(id)
CROSS  JOIN LATERAL (
           SELECT pr.id, pr.tenant_id, pr.name, pr.hsn_code, pr.gst_rate_bps, pr.is_active
           FROM   inventory.products pr
           WHERE  pr.id = x.id
           LIMIT  1
       ) p
WHERE  p.tenant_id = sqlc.arg('tenant_id')::uuid;

-- name: ListProductIDsByPendingMakerKeys :many
-- The products of the company still waiting on one of the supplier source keys asked (their import
-- named the maker before its supplier landed): the relink of a landed supplier. Bounded by the keys a
-- chunk lands; served by idx_products_pending_maker_key.
SELECT id, pending_maker_key
FROM   inventory.products
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
AND    pending_maker_key = ANY(sqlc.arg(keys)::text[])
ORDER  BY created_at, id;

-- name: GetProductByIDForUpdate :one
-- Column order MUST match GetProductByID. The row lock of the UpdateByID path (TDL UpdateFn): a
-- concurrent read-modify-write of the product (a hand edit, the maker relink) waits here until the
-- holder commits, so neither writes its stale copy over the other.
SELECT id, tenant_id, sku, name, dosage_form, pack_size, hsn_code,
       gst_rate_bps, manufacturer, is_active,
       created_at, updated_at,
       created_by_membership_id, reorder_level, expiry_alert_threshold_days,
       product_category,
       gst_rate_id, default_sale_rate_paise, generic_name, composition, storage_condition, drug_schedule_class_id,
       own_brand, operator_person_id,
       import_id, source_key, pending_maker_key, name_key
FROM   inventory.products
WHERE  id = $1
FOR UPDATE;

-- name: ListProductsForUpdate :many
-- The products asked, locked in id order (one fixed order, so two writers of overlapping sets cannot
-- deadlock): the load of UpdateByIDs. Column order MUST match GetProductByID.
SELECT id, tenant_id, sku, name, dosage_form, pack_size, hsn_code,
       gst_rate_bps, manufacturer, is_active,
       created_at, updated_at,
       created_by_membership_id, reorder_level, expiry_alert_threshold_days,
       product_category,
       gst_rate_id, default_sale_rate_paise, generic_name, composition, storage_condition, drug_schedule_class_id,
       own_brand, operator_person_id,
       import_id, source_key, pending_maker_key, name_key
FROM   inventory.products
WHERE  id = ANY(sqlc.arg(ids)::uuid[])
ORDER  BY id
FOR UPDATE;

-- name: UpdateProductsMany :exec
-- UpdateProduct for many products in one statement (the whole state of each, as UpdateProduct writes it):
-- UPDATE ... FROM unnest, the pattern of InsertProducts. A missing optional value travels as the array's
-- neutral element and is stored NULL: '' for dosage form, pack size, HSN and the pending maker key, -1 for
-- the rate; the uuid array carries NULLs. The rows are locked FOR UPDATE by ListProductsForUpdate in the
-- same transaction.
UPDATE inventory.products p
SET    name                        = u.name,
       gst_rate_bps                = NULLIF(u.gst_rate_bps, -1),
       manufacturer                = u.manufacturer,
       is_active                   = u.is_active,
       updated_at                  = u.updated_at,
       reorder_level               = u.reorder_level,
       expiry_alert_threshold_days = u.expiry_alert_threshold_days,
       product_category            = u.product_category,
       gst_rate_id                 = u.gst_rate_id,
       default_sale_rate_paise     = u.default_sale_rate_paise,
       generic_name                = u.generic_name,
       composition                 = u.composition,
       storage_condition           = u.storage_condition,
       drug_schedule_class_id      = u.drug_schedule_class_id,
       dosage_form                 = NULLIF(u.dosage_form, ''),
       pack_size                   = NULLIF(u.pack_size, ''),
       hsn_code                    = NULLIF(u.hsn_code, ''),
       pending_maker_key           = NULLIF(u.pending_maker_key, '')
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(names)::text[]) AS name,
               unnest(sqlc.arg(gst_rate_bps)::int[]) AS gst_rate_bps,
               unnest(sqlc.arg(manufacturers)::text[]) AS manufacturer,
               unnest(sqlc.arg(is_active)::boolean[]) AS is_active,
               unnest(sqlc.arg(updated_ats)::timestamptz[]) AS updated_at,
               unnest(sqlc.arg(reorder_levels)::int[]) AS reorder_level,
               unnest(sqlc.arg(expiry_alert_threshold_days)::int[]) AS expiry_alert_threshold_days,
               unnest(sqlc.arg(product_categories)::text[]) AS product_category,
               unnest(sqlc.arg(gst_rate_ids)::uuid[]) AS gst_rate_id,
               unnest(sqlc.arg(default_sale_rate_paise)::bigint[]) AS default_sale_rate_paise,
               unnest(sqlc.arg(generic_names)::text[]) AS generic_name,
               unnest(sqlc.arg(compositions)::text[]) AS composition,
               unnest(sqlc.arg(storage_conditions)::text[]) AS storage_condition,
               unnest(sqlc.arg(drug_schedule_class_ids)::uuid[]) AS drug_schedule_class_id,
               unnest(sqlc.arg(dosage_forms)::text[]) AS dosage_form,
               unnest(sqlc.arg(pack_sizes)::text[]) AS pack_size,
               unnest(sqlc.arg(hsn_codes)::text[]) AS hsn_code,
               unnest(sqlc.arg(pending_maker_keys)::text[]) AS pending_maker_key) AS u
WHERE  p.id = u.id;

-- name: ListPendingMakerKeysOfProducts :many
-- The distinct keys the products asked still wait on (a chunk's own commit asks whether its products
-- name a supplier that has landed meanwhile).
SELECT DISTINCT pending_maker_key
FROM   inventory.products
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
AND    id = ANY(sqlc.arg(ids)::uuid[])
AND    pending_maker_key IS NOT NULL;

-- name: ListProductStockByIDs :many
-- The rows of a page a walk answered (product_walks.sql), with the same columns as GetProductStockByID.
SELECT p.id, p.tenant_id, p.sku, p.name, p.dosage_form, p.pack_size, p.hsn_code,
       p.gst_rate_bps, p.manufacturer, p.is_active, p.created_at, p.updated_at,
       p.reorder_level, p.expiry_alert_threshold_days, p.product_category,
       p.gst_rate_id, p.default_sale_rate_paise, p.generic_name, p.composition, p.storage_condition, p.drug_schedule_class_id,
       p.own_brand,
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
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL
                           THEN b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined ELSE 0 END) AS stock_available,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL THEN 0
                           ELSE b.quantity_on_hand - b.quantity_reserved - b.quantity_quarantined END) AS stock_unsellable,
                  SUM(CASE WHEN b.expiry_date >= sqlc.arg('min_sellable')::date AND b.mrp_paise IS NOT NULL AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL
                           THEN b.quantity_on_hand - b.quantity_quarantined ELSE 0 END) AS stock_sellable,
                  MIN(b.expiry_date) FILTER (WHERE b.expiry_date >= sqlc.arg('min_sellable')::date
                                              AND  b.mrp_paise IS NOT NULL
                                              AND  b.batch_number IS NOT NULL AND b.blocked_at IS NULL
                                              AND  b.quantity_on_hand - b.quantity_quarantined > 0) AS earliest_expiry
           FROM   inventory.batches b
           WHERE  b.product_id = p.id
           AND    b.tenant_id  = p.tenant_id
       ) s ON true
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    p.id = ANY(sqlc.arg('ids')::uuid[]);

