-- Batch queries — inventory.batches is tenant-scoped + RLS-FORCE.
-- Composite-FK on (product_id, tenant_id) → products(id, tenant_id)
-- guarantees same-tenant linkage at the DB.

-- name: InsertBatch :exec
INSERT INTO inventory.batches (
    id, product_id, tenant_id, batch_number,
    manufacture_date, expiry_date,
    manufacturer_name, manufacturing_licence_number,
    mrp_paise, purchase_price_paise,
    quantity_on_hand, version,
    created_at, updated_at,
    supplier_id, created_by_membership_id, operator_person_id, import_id, source_key
) VALUES (
    $1, $2, $3, $4,
    $5, $6,
    $7, $8,
    $9, $10,
    $11, $12,
    $13, $14,
    $15, $16, $17, $18, $19
);

-- name: GetBatchByID :one
SELECT id, product_id, tenant_id, batch_number,
       manufacture_date, expiry_date,
       manufacturer_name, manufacturing_licence_number,
       mrp_paise, purchase_price_paise,
       quantity_on_hand, version,
       created_at, updated_at,
       created_by_membership_id,
       quantity_reserved, quantity_quarantined,
       supplier_id, operator_person_id,
       import_id, source_key, pending_maker_key, opening_stock_pending, batch_number_key,
       committed_at, replaced_by_batch_id, rebatch_in_transit, blocked_at, block_reason
FROM   inventory.batches
WHERE  id = $1;

-- name: GetBatchByProductAndNumber :one
-- The batch a manufacturer's batch number names for a product (unique per product): a goods receipt
-- finds the batch it adds stock to, or learns it must create it. Served by uq_batches_product_number.
SELECT id, product_id, tenant_id, batch_number,
       manufacture_date, expiry_date,
       manufacturer_name, manufacturing_licence_number,
       mrp_paise, purchase_price_paise,
       quantity_on_hand, version,
       created_at, updated_at,
       created_by_membership_id,
       quantity_reserved, quantity_quarantined,
       supplier_id, operator_person_id,
       import_id, source_key, pending_maker_key, opening_stock_pending, batch_number_key,
       committed_at, replaced_by_batch_id, rebatch_in_transit, blocked_at, block_reason
FROM   inventory.batches
WHERE  product_id = $1
AND    batch_number = sqlc.arg(batch_number)::text;

-- name: LockBatchForUpdate :one
-- Pessimistic row-level lock for the UpdateByID path. Concurrent
-- callers block here until the holding tx commits/rolls back. Returns
-- ErrNoRows (→ batch.ErrNotFound) on a missing row.
SELECT id
FROM   inventory.batches
WHERE  id = $1
FOR UPDATE;

-- name: UpdateBatchWithVersionCheck :execrows
-- Optimistic-concurrency UPDATE. Returns rows-affected so the adapter
-- can branch on 0 → ErrConcurrencyConflict. The `version_expected`
-- predicate is the load-bearing concurrency token; `version + 1` ships
-- the bumped value back.
UPDATE inventory.batches
SET    quantity_on_hand = $2,
       version          = $3,
       updated_at       = $4,
       manufacturer_name = $5,
       manufacturing_licence_number = $6,
       batch_number     = sqlc.narg(batch_number),
       quantity_reserved = sqlc.arg(quantity_reserved),
       quantity_quarantined = sqlc.arg(quantity_quarantined),
       purchase_price_paise = sqlc.narg(purchase_price_paise),
       expiry_date      = sqlc.narg(expiry_date),
       manufacture_date = sqlc.narg(manufacture_date),
       mrp_paise        = sqlc.narg(mrp_paise),
       supplier_id      = sqlc.narg(supplier_id),
       pending_maker_key = sqlc.narg(pending_maker_key),
       opening_stock_pending = sqlc.narg(opening_stock_pending),
       committed_at     = COALESCE(committed_at, sqlc.narg(committed_at)),
       blocked_at       = sqlc.narg(blocked_at),
       block_reason     = sqlc.narg(block_reason)
WHERE  id = $1
AND    version = sqlc.arg(version_expected);

-- A product's batch list is ordered expiry_date DESC NULLS FIRST, id DESC: the order of idx_batches_product
-- (product_id, expiry_date DESC, id DESC), whose DESC default is NULLS FIRST. A batch without an expiry (an
-- imported one) therefore leads the list (it waits for its expiry to be filled) and is listed whatever
-- include_expired says (it is not expired, only not sellable).
-- A keyset predicate over a nullable column is a disjunction, so the page is the merge of two walks of that
-- index, in ONE statement (one snapshot: a batch whose expiry is filled meanwhile is read once):
--   the batches without an expiry, after the cursor id: the cursor of a batch without an expiry carries its
--     id, the first page uuid.Max, and a cursor on a dated batch uuid.Nil, which ends this walk;
--   the dated batches from min_expiry (the sellable bound, or -infinity when expired ones are included)
--     after the cursor (expiry_date, id): the first page and a cursor in the no-expiry region bind the
--     sentinels.
-- Each walk is a recursive chain of LIMIT 1 seeks down the index, at most a page of steps, the page the first
-- keys of the two walks, then read by its keys. Why this shape (the purchase lists' fix, lane PL round 1, C-1):
-- the planner prices a product's rows at the table's frequency times the company's share, a few tens for a
-- product with pages of batches, and then reads them all (a bitmap scan) and sorts them. A seek reads one
-- row whatever the product's size, and binds the product and its bound as parameters of a LATERAL (the
-- cursor behind OFFSET 0), so one parameterised plan serves every product. A page never reads the product's
-- history.
-- name: ListBatchesByProductPage :many
WITH RECURSIVE no_expiry AS (
    SELECT x.id, 1 AS n
    FROM   (SELECT sqlc.arg(no_expiry_cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id
             FROM   inventory.batches y
             WHERE  y.product_id = sqlc.arg(product_id)::uuid
             AND    y.expiry_date IS NULL
             AND    y.id < c.id
             ORDER  BY y.expiry_date DESC NULLS FIRST, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, w.n + 1
    FROM   no_expiry w
    CROSS  JOIN LATERAL (
             SELECT y.id
             FROM   inventory.batches y
             WHERE  y.product_id = sqlc.arg(product_id)::uuid
             AND    y.expiry_date IS NULL
             AND    y.id < w.id
             ORDER  BY y.expiry_date DESC NULLS FIRST, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('limit')::integer
), dated AS (
    SELECT x.id, x.expiry_date, c.min_expiry, 1 AS n
    FROM   (SELECT sqlc.arg(min_expiry)::date AS min_expiry, sqlc.arg(cursor_expiry_date)::date AS expiry_date, sqlc.arg(cursor_id)::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.expiry_date
             FROM   inventory.batches y
             WHERE  y.product_id = sqlc.arg(product_id)::uuid
             AND    y.expiry_date >= c.min_expiry
             AND    (y.expiry_date, y.id) < (c.expiry_date, c.id)
             ORDER  BY y.expiry_date DESC NULLS FIRST, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.expiry_date, w.min_expiry, w.n + 1
    FROM   dated w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.expiry_date
             FROM   inventory.batches y
             WHERE  y.product_id = sqlc.arg(product_id)::uuid
             AND    y.expiry_date >= w.min_expiry
             AND    (y.expiry_date, y.id) < (w.expiry_date, w.id)
             ORDER  BY y.expiry_date DESC NULLS FIRST, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('limit')::integer
)
SELECT t.id, t.product_id, t.tenant_id, t.batch_number,
       t.manufacture_date, t.expiry_date,
       t.manufacturer_name, t.manufacturing_licence_number,
       t.mrp_paise, t.purchase_price_paise,
       t.quantity_on_hand, t.version,
       t.created_at, t.updated_at,
       t.created_by_membership_id,
       t.quantity_reserved, t.quantity_quarantined,
       t.supplier_id, t.operator_person_id,
       t.import_id, t.source_key, t.pending_maker_key, t.opening_stock_pending, t.batch_number_key,
       t.committed_at, t.replaced_by_batch_id, t.rebatch_in_transit, t.blocked_at, t.block_reason
FROM   (SELECT k.id, k.expiry_date
        FROM   (SELECT id, NULL::date AS expiry_date FROM no_expiry
                UNION ALL
                SELECT id, expiry_date FROM dated) k
        ORDER  BY k.expiry_date DESC NULLS FIRST, k.id DESC
        LIMIT  sqlc.arg('limit')::integer) p
JOIN   inventory.batches t ON t.id = p.id
ORDER  BY p.expiry_date DESC NULLS FIRST, p.id DESC;

-- name: ListFefoBatchesForProduct :many
-- FEFO (First Expired First Out) ordering per BRD §6.5 — feeds the
-- dispatch picker so warehouse staff pull oldest-expiring inventory
-- first. Filters: live + in-stock + not-yet-expired. Order: expiry_date
-- ASC, id ASC. No pagination — the dispatch picker needs the FULL set.
-- min_sellable is the ONE expiry bound (common/expiry.MinSellableExpiry): a batch
-- is sellable exactly when expiry_date >= min_sellable. Only batches with FREE
-- units (on hand minus reserved minus quarantined) are returned. A batch without
-- an expiry (NULL) is never returned: it cannot be reserved or sold (the NULL
-- comparison is false; IS NOT NULL says so). Nor is a batch without an MRP: the
-- invoice refuses it, so a reservation must not take it (preflight M12), nor one without a batch number
-- (an imported batch: the number is printed on the invoice, owner 2026-12-14). Column order MUST match
-- inventory.batches so sqlc returns the db.InventoryBatch model.
SELECT id, product_id, tenant_id, batch_number,
       manufacture_date, expiry_date,
       manufacturer_name, manufacturing_licence_number,
       mrp_paise, purchase_price_paise,
       quantity_on_hand, version,
       created_at, updated_at,
       created_by_membership_id,
       quantity_reserved, quantity_quarantined,
       supplier_id, operator_person_id,
       import_id, source_key, pending_maker_key, opening_stock_pending, batch_number_key,
       committed_at, replaced_by_batch_id, rebatch_in_transit, blocked_at, block_reason
FROM   inventory.batches
WHERE  product_id = $1
AND    quantity_on_hand - quantity_reserved - quantity_quarantined > 0
AND    expiry_date IS NOT NULL
AND    expiry_date >= sqlc.arg('min_sellable')::date
AND    mrp_paise IS NOT NULL
AND    batch_number IS NOT NULL
AND    blocked_at IS NULL
ORDER  BY expiry_date ASC, id ASC;

-- name: ListBatchesForExpiryScan :many
-- ExpiryScanJob workhorse. Every live batch of the tenant that still holds units
-- not set apart (on hand minus quarantined > 0), with its product. The scan
-- decides the tier and whether the printed expiry has passed in Go with
-- common/expiry, the one rule; this query only narrows to batches with stock and
-- an expiry (a batch without one, an imported batch, has nothing to alert on).
-- $1 = tenant_id.
SELECT b.id AS batch_id, b.product_id, COALESCE(b.batch_number, b.source_key, '')::text AS batch_number, b.expiry_date,
       b.quantity_on_hand, b.quantity_reserved, b.quantity_quarantined,
       p.sku, p.name AS product_name, p.expiry_alert_threshold_days
FROM   inventory.batches b
JOIN   inventory.products p
    ON p.id        = b.product_id
   AND p.tenant_id = b.tenant_id
WHERE  b.tenant_id = $1
AND    b.quantity_on_hand - b.quantity_quarantined > 0
AND    b.expiry_date IS NOT NULL
ORDER  BY b.expiry_date ASC, b.id ASC;

-- name: ListProductsBelowReorderForTenant :many
-- ReorderScanJob workhorse. Per-tenant scan returning products where
--   reorder_level > 0 AND
--   SUM(sellable batches' on-hand units, quarantined excluded) < reorder_level
-- A sellable batch is one with expiry_date >= min_sellable (the one bound), an MRP and a batch number
-- (FEFO leaves a batch without either out, preflight M12).
-- LEFT JOIN so products with NO sellable stock still surface.
-- $1 = tenant_id, min_sellable = common/expiry.MinSellableExpiry.
SELECT p.id, p.sku, p.reorder_level,
       COALESCE(SUM(b.quantity_on_hand - b.quantity_quarantined), 0)::bigint AS stock_on_hand
FROM   inventory.products p
LEFT JOIN inventory.batches b
    ON  b.product_id = p.id
    AND b.tenant_id  = p.tenant_id
    AND b.quantity_on_hand - b.quantity_quarantined > 0
    AND b.expiry_date >= sqlc.arg('min_sellable')::date
    AND b.mrp_paise IS NOT NULL
    AND b.batch_number IS NOT NULL AND b.blocked_at IS NULL
WHERE  p.tenant_id = $1
AND    p.is_active
AND    p.reorder_level > 0
GROUP  BY p.id, p.sku, p.reorder_level
HAVING COALESCE(SUM(b.quantity_on_hand - b.quantity_quarantined), 0) < p.reorder_level
ORDER  BY p.id ASC;

-- name: ListIncompleteBatchesForProduct :many
-- The product's batches FEFO leaves out only for a gap: free units, and no batch number, or no expiry,
-- or a sellable expiry but no MRP (imported batches). A reservation that falls short names the first as
-- the gap to fill (completeness.MissingError): a missing batch number, then a missing expiry, before a
-- missing MRP, then oldest first.
-- Column order MUST match inventory.batches so sqlc returns the db.InventoryBatch model.
SELECT id, product_id, tenant_id, batch_number,
       manufacture_date, expiry_date,
       manufacturer_name, manufacturing_licence_number,
       mrp_paise, purchase_price_paise,
       quantity_on_hand, version,
       created_at, updated_at,
       created_by_membership_id,
       quantity_reserved, quantity_quarantined,
       supplier_id, operator_person_id,
       import_id, source_key, pending_maker_key, opening_stock_pending, batch_number_key,
       committed_at, replaced_by_batch_id, rebatch_in_transit, blocked_at, block_reason
FROM   inventory.batches
WHERE  product_id = $1
AND    quantity_on_hand - quantity_reserved - quantity_quarantined > 0
AND    blocked_at IS NULL
AND    (batch_number IS NULL OR expiry_date IS NULL OR (mrp_paise IS NULL AND expiry_date >= sqlc.arg('min_sellable')::date))
ORDER  BY batch_number IS NOT NULL, expiry_date IS NOT NULL, created_at ASC, id ASC;

-- name: InsertBatches :exec
-- The workbook importer's batches (batch.NewImported): one multi-row statement for a chunk of ONE
-- tenant. INSERT ... SELECT FROM unnest, never COPY: COPY FROM is refused on a table with
-- row-level security, and batches has FORCE RLS (ADR 0080). An imported batch carries no events and
-- holds its opening stock already (quantity_on_hand at the version ApplyMovement left; 0 and 0 for
-- none): the chunk posts that stock as one inbound movement in the same transaction
-- (InsertStockMovements), as a hand-made batch is inserted holding its opening stock. A missing
-- optional value travels as the array's neutral element and is stored NULL: '' for the texts (the
-- batch number too: MARG's "no batch" row),
-- -1 for the amounts, NULL for the dates, the supplier and the author not set (exactly one of
-- created_by_membership_id and operator_person_id is, ADR 0080). The composite foreign key refuses a
-- product of another tenant; uq_batches_product_number a batch number the product already has.
INSERT INTO inventory.batches (
    id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
    manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise,
    supplier_id, created_by_membership_id, operator_person_id, import_id, source_key, pending_maker_key, opening_stock_pending,
    quantity_on_hand, version, created_at, updated_at
)
SELECT u.id, u.product_id, sqlc.arg(tenant_id)::uuid, NULLIF(u.batch_number, ''), u.manufacture_date, u.expiry_date,
       NULLIF(u.manufacturer_name, ''), NULLIF(u.manufacturing_licence_number, ''),
       NULLIF(u.mrp_paise, -1), NULLIF(u.purchase_price_paise, -1),
       u.supplier_id, u.created_by_membership_id, u.operator_person_id, u.import_id, NULLIF(u.source_key, ''), NULLIF(u.pending_maker_key, ''), NULLIF(u.opening_stock_pending, ''),
       u.quantity_on_hand, u.version, u.created_at, u.created_at
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(product_ids)::uuid[]) AS product_id,
               unnest(sqlc.arg(batch_numbers)::text[]) AS batch_number,
               unnest(sqlc.arg(manufacture_dates)::date[]) AS manufacture_date,
               unnest(sqlc.arg(expiry_dates)::date[]) AS expiry_date,
               unnest(sqlc.arg(manufacturer_names)::text[]) AS manufacturer_name,
               unnest(sqlc.arg(manufacturing_licence_numbers)::text[]) AS manufacturing_licence_number,
               unnest(sqlc.arg(mrp_paise)::bigint[]) AS mrp_paise,
               unnest(sqlc.arg(purchase_price_paise)::bigint[]) AS purchase_price_paise,
               unnest(sqlc.arg(supplier_ids)::uuid[]) AS supplier_id,
               unnest(sqlc.arg(created_by_membership_ids)::uuid[]) AS created_by_membership_id,
               unnest(sqlc.arg(operator_person_ids)::uuid[]) AS operator_person_id,
               unnest(sqlc.arg(import_ids)::uuid[]) AS import_id,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key,
               unnest(sqlc.arg(pending_maker_keys)::text[]) AS pending_maker_key,
               unnest(sqlc.arg(opening_stocks_pending)::text[]) AS opening_stock_pending,
               unnest(sqlc.arg(quantities_on_hand)::bigint[]) AS quantity_on_hand,
               unnest(sqlc.arg(versions)::bigint[]) AS version,
               unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at) AS u;

-- name: ListBatchIDsBySourceKeys :many
-- The batches landed from one of the source keys asked (an import's own claim on the record, design
-- 2026-12-12 section 4.2.1): the record and the import that landed it. Bounded by the keys asked
-- (one chunk's rows); served by uq_batches_source_key.
SELECT id, source_key, import_id
FROM   inventory.batches
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
AND    source_key = ANY(sqlc.arg(source_keys)::text[]);

-- name: ListBatchIDsByNumbers :many
-- The batches holding one of the (product, batch number) pairs asked (uq_batches_product_number): an
-- import names the record a row's batch number clashes with (rule 4). Bounded by the pairs asked (one
-- chunk's rows); served by uq_batches_product_number.
SELECT b.id, b.product_id, b.batch_number
FROM   (SELECT unnest(sqlc.arg(product_ids)::uuid[]) AS product_id,
               unnest(sqlc.arg(batch_numbers)::text[]) AS batch_number) AS k
JOIN   inventory.batches b ON b.product_id = k.product_id AND b.batch_number = k.batch_number
WHERE  b.tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: ListBatchesForUpdate :many
-- The batches asked, locked in id order (one fixed order, so two writers of overlapping sets cannot
-- deadlock): the load of UpdateByIDs. Column order MUST match GetBatchByID.
SELECT id, product_id, tenant_id, batch_number,
       manufacture_date, expiry_date,
       manufacturer_name, manufacturing_licence_number,
       mrp_paise, purchase_price_paise,
       quantity_on_hand, version,
       created_at, updated_at,
       created_by_membership_id,
       quantity_reserved, quantity_quarantined,
       supplier_id, operator_person_id,
       import_id, source_key, pending_maker_key, opening_stock_pending, batch_number_key,
       committed_at, replaced_by_batch_id, rebatch_in_transit, blocked_at, block_reason
FROM   inventory.batches
WHERE  id = ANY(sqlc.arg(ids)::uuid[])
ORDER  BY id
FOR UPDATE;

-- name: UpdateBatchesMany :exec
-- UpdateBatchWithVersionCheck for many batches in one statement (the whole state of each): UPDATE ... FROM
-- unnest. The rows are locked FOR UPDATE by ListBatchesForUpdate in the same transaction, so no other
-- writer can move the version between the load and this write: the version predicate of the single-row
-- statement is not needed. Neutral elements stored NULL: '' for the batch number, the maker name and
-- licence, the pending key and the pending opening stock, -1 for the amounts; the date and uuid arrays carry NULLs.
UPDATE inventory.batches b
SET    quantity_on_hand             = u.quantity_on_hand,
       version                      = u.version,
       updated_at                   = u.updated_at,
       batch_number                 = NULLIF(u.batch_number, ''),
       manufacturer_name            = NULLIF(u.manufacturer_name, ''),
       manufacturing_licence_number = NULLIF(u.manufacturing_licence_number, ''),
       quantity_reserved            = u.quantity_reserved,
       quantity_quarantined         = u.quantity_quarantined,
       purchase_price_paise         = NULLIF(u.purchase_price_paise, -1),
       expiry_date                  = u.expiry_date,
       manufacture_date             = u.manufacture_date,
       mrp_paise                    = NULLIF(u.mrp_paise, -1),
       supplier_id                  = u.supplier_id,
       pending_maker_key            = NULLIF(u.pending_maker_key, ''),
       opening_stock_pending        = NULLIF(u.opening_stock_pending, ''),
       committed_at                 = COALESCE(b.committed_at, u.committed_at),
       blocked_at                   = u.blocked_at,
       block_reason                 = NULLIF(u.block_reason, '')
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(quantities_on_hand)::bigint[]) AS quantity_on_hand,
               unnest(sqlc.arg(versions)::bigint[]) AS version,
               unnest(sqlc.arg(updated_ats)::timestamptz[]) AS updated_at,
               unnest(sqlc.arg(batch_numbers)::text[]) AS batch_number,
               unnest(sqlc.arg(manufacturer_names)::text[]) AS manufacturer_name,
               unnest(sqlc.arg(manufacturing_licence_numbers)::text[]) AS manufacturing_licence_number,
               unnest(sqlc.arg(quantities_reserved)::bigint[]) AS quantity_reserved,
               unnest(sqlc.arg(quantities_quarantined)::bigint[]) AS quantity_quarantined,
               unnest(sqlc.arg(purchase_price_paise)::bigint[]) AS purchase_price_paise,
               unnest(sqlc.arg(expiry_dates)::date[]) AS expiry_date,
               unnest(sqlc.arg(manufacture_dates)::date[]) AS manufacture_date,
               unnest(sqlc.arg(mrp_paise)::bigint[]) AS mrp_paise,
               unnest(sqlc.arg(supplier_ids)::uuid[]) AS supplier_id,
               unnest(sqlc.arg(pending_maker_keys)::text[]) AS pending_maker_key,
               unnest(sqlc.arg(opening_stocks_pending)::text[]) AS opening_stock_pending,
               unnest(sqlc.arg(committed_ats)::timestamptz[]) AS committed_at,
               unnest(sqlc.arg(blocked_ats)::timestamptz[]) AS blocked_at,
               unnest(sqlc.arg(block_reasons)::text[]) AS block_reason) AS u
WHERE  b.id = u.id;

-- name: ListBatchIDsByPendingMakerKeys :many
-- The batches of the company still waiting on one of the supplier source keys asked: the relink of a
-- landed supplier. Served by idx_batches_pending_maker_key.
SELECT id, pending_maker_key
FROM   inventory.batches
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
AND    pending_maker_key = ANY(sqlc.arg(keys)::text[])
ORDER  BY created_at, id;

-- name: ListPendingMakerKeysOfBatches :many
-- The distinct keys the batches asked still wait on (a chunk's own commit asks whether its batches
-- name a supplier that has landed meanwhile).
SELECT DISTINCT pending_maker_key
FROM   inventory.batches
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
AND    id = ANY(sqlc.arg(ids)::uuid[])
AND    pending_maker_key IS NOT NULL;
