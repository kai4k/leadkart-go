-- name: CompletenessProductCounts :one
-- GET /data-completeness (workbook importer Task 12): the company's active products (the product
-- list's default status: an inactive product blocks nothing the company still does), how many miss a
-- field, and how many miss each one. Every predicate is the list's ?missing= filter and mirrors
-- product.Presence.MissingFields (TestCompletenessCounts_Inventory_MatchTheDomain holds them equal):
-- a missing drug schedule counts only while the company requires one (schedule_required). One pass
-- over the company's catalogue.
SELECT count(*)::bigint AS records,
       count(*) FILTER (WHERE p.dosage_form IS NULL OR p.pack_size IS NULL OR p.hsn_code IS NULL OR p.gst_rate_bps IS NULL
                           OR (sqlc.arg('schedule_required')::boolean AND p.drug_schedule_class_id IS NULL))::bigint AS incomplete,
       count(*) FILTER (WHERE p.dosage_form IS NULL)::bigint AS dosage_form,
       count(*) FILTER (WHERE p.pack_size IS NULL)::bigint AS pack_size,
       count(*) FILTER (WHERE p.hsn_code IS NULL)::bigint AS hsn_code,
       count(*) FILTER (WHERE p.gst_rate_bps IS NULL)::bigint AS gst_rate,
       count(*) FILTER (WHERE sqlc.arg('schedule_required')::boolean AND p.drug_schedule_class_id IS NULL)::bigint AS drug_schedule
FROM   inventory.products p
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    p.is_active;

-- name: CompletenessBatchCounts :one
-- The batches of the company's active products (what the product list's batch.<field> filter reaches
-- under its default status) and how many miss a printed field; per field, the PRODUCTS with a batch
-- missing it (DISTINCT product_id: the rows the list's batch.<field> filter opens, so two incomplete
-- batches of one product count it once). Every predicate is the list's batch.<field> filter and mirrors
-- batch.MissingFields.
SELECT count(*)::bigint AS records,
       count(*) FILTER (WHERE b.batch_number IS NULL OR b.expiry_date IS NULL OR b.mrp_paise IS NULL OR b.purchase_price_paise IS NULL
                           OR b.manufacturer_name IS NULL OR b.manufacturing_licence_number IS NULL
                           OR b.opening_stock_pending IS NOT NULL)::bigint AS incomplete,
       count(DISTINCT b.product_id) FILTER (WHERE b.batch_number IS NULL)::bigint AS batch_number,
       count(DISTINCT b.product_id) FILTER (WHERE b.expiry_date IS NULL)::bigint AS expiry_date,
       count(DISTINCT b.product_id) FILTER (WHERE b.mrp_paise IS NULL)::bigint AS mrp,
       count(DISTINCT b.product_id) FILTER (WHERE b.purchase_price_paise IS NULL)::bigint AS purchase_price,
       count(DISTINCT b.product_id) FILTER (WHERE b.manufacturer_name IS NULL)::bigint AS manufacturer_name,
       count(DISTINCT b.product_id) FILTER (WHERE b.manufacturing_licence_number IS NULL)::bigint AS manufacturing_licence_number,
       count(DISTINCT b.product_id) FILTER (WHERE b.opening_stock_pending IS NOT NULL)::bigint AS opening_stock
FROM   inventory.batches b
JOIN   inventory.products p ON p.id = b.product_id AND p.tenant_id = b.tenant_id
WHERE  b.tenant_id = sqlc.arg('tenant_id')
AND    p.is_active;
