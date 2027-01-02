-- StockMovement queries — inventory.stock_movements is tenant-scoped +
-- RLS-FORCE. Append-only ledger: NO UPDATE, NO DELETE queries.

-- name: InsertStockMovement :exec
INSERT INTO inventory.stock_movements (
    id, batch_id, product_id, tenant_id,
    type, quantity, quantity_on_hand_after,
    reason, actor_membership_id, source_reference,
    occurred_at, correctable, reverses_movement_id
) VALUES (
    $1, $2, $3, $4,
    $5, $6, $7,
    $8, $9, $10,
    $11, $12, $13
);

-- name: InsertStockMovements :exec
-- The workbook importer's opening stock (stockmovement.NewImported): one inbound row per imported batch
-- that has stock, ONE multi-row statement for a chunk of ONE tenant. INSERT ... SELECT FROM unnest,
-- never COPY: COPY FROM is refused on a table with row-level security (ADR 0080). Exactly one author
-- is set (chk_stock_movements_one_author): the membership, or the LeadKart staff person of an operator
-- import; the other travels NULL. The composite foreign key refuses a batch of another tenant. Each
-- movement names the import that posted it in source_reference ("import:<import_id>"); an empty
-- element travels NULL.
INSERT INTO inventory.stock_movements (
    id, batch_id, product_id, tenant_id, type, quantity, quantity_on_hand_after,
    reason, actor_membership_id, operator_person_id, source_reference, occurred_at
)
SELECT u.id, u.batch_id, u.product_id, sqlc.arg(tenant_id)::uuid, 'inbound', u.quantity, u.quantity,
       u.reason, u.actor_membership_id, u.operator_person_id, NULLIF(u.source_reference, ''), u.occurred_at
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(batch_ids)::uuid[]) AS batch_id,
               unnest(sqlc.arg(product_ids)::uuid[]) AS product_id,
               unnest(sqlc.arg(quantities)::bigint[]) AS quantity,
               unnest(sqlc.arg(reasons)::text[]) AS reason,
               unnest(sqlc.arg(actor_membership_ids)::uuid[]) AS actor_membership_id,
               unnest(sqlc.arg(operator_person_ids)::uuid[]) AS operator_person_id,
               unnest(sqlc.arg(source_references)::text[]) AS source_reference,
               unnest(sqlc.arg(occurred_ats)::timestamptz[]) AS occurred_at) AS u;

-- name: GetStockMovementByID :one
SELECT id, batch_id, product_id, tenant_id,
       type, quantity, quantity_on_hand_after,
       reason, actor_membership_id, source_reference,
       occurred_at, operator_person_id, correctable, reverses_movement_id
FROM   inventory.stock_movements
WHERE  id = $1;

-- name: ListMovementsByBatchPage :many
-- Cursor-paginated ledger read per ADR 0038. Keyset on (occurred_at, id) DESC.
-- $4 = type filter (empty = no filter).
-- $5 = page_size + 1 (peek-one-extra).
SELECT id, batch_id, product_id, tenant_id,
       type, quantity, quantity_on_hand_after,
       reason, actor_membership_id, source_reference,
       occurred_at, operator_person_id, correctable, reverses_movement_id
FROM   inventory.stock_movements
WHERE  batch_id = $1
AND    (sqlc.arg(type)::text = '' OR type = sqlc.arg(type))
AND    (occurred_at, id) < (sqlc.arg(cursor_occurred_at)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY occurred_at DESC, id DESC
LIMIT  sqlc.arg('limit');

-- name: ListMovementsByProductPage :many
-- The ledger of a WHOLE product across its batches (C-5), newest first, keyset on (occurred_at, id) DESC
-- per ADR 0038, each row carrying the name of its batch: its number, else (an imported batch without
-- one) its source key. The batch is read per line by its key, a LATERAL lookup on the composite key the
-- ledger's own foreign key uses: the LIMIT keeps the subquery from being flattened into a join, so the
-- planner never derives the company and product parameters on the batch side and never walks the
-- company's batches (G5 review gate: the join walked idx_inventory_batches_tenant_expiry; a generic plan ANDed it
-- with the product's batches once the statistics saw many companies). The lookup also names the product,
-- so a line never takes the name of another product's batch. At most row_limit lookups.
-- type '' = every type. Served by idx_movements_product_keyset (tenant, product, occurred_at, id).
SELECT m.id, m.batch_id, m.product_id, m.tenant_id,
       m.type, m.quantity, m.quantity_on_hand_after,
       m.reason, m.actor_membership_id, m.source_reference,
       m.occurred_at, m.operator_person_id, m.correctable, m.reverses_movement_id, b.batch_number
FROM   inventory.stock_movements m
CROSS  JOIN LATERAL (
           SELECT COALESCE(lb.batch_number, lb.source_key, '')::text AS batch_number
           FROM   inventory.batches lb
           WHERE  lb.id = m.batch_id AND lb.tenant_id = m.tenant_id AND lb.product_id = m.product_id
           LIMIT  1
       ) b
WHERE  m.tenant_id = sqlc.arg('tenant_id')
AND    m.product_id = sqlc.arg('product_id')
AND    (sqlc.arg('type')::text = '' OR m.type = sqlc.arg('type'))
AND    (m.occurred_at, m.id) < (sqlc.arg('cursor_occurred_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY m.occurred_at DESC, m.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListMovementsByReference :many
SELECT id, batch_id, product_id, tenant_id,
       type, quantity, quantity_on_hand_after,
       reason, actor_membership_id, source_reference,
       occurred_at, operator_person_id, correctable, reverses_movement_id
FROM   inventory.stock_movements
WHERE  tenant_id = sqlc.arg('tenant_id') AND source_reference = sqlc.arg('source_reference')
ORDER  BY occurred_at, id;

-- name: ListReversedMovements :many
SELECT reverses_movement_id
FROM   inventory.stock_movements
WHERE  tenant_id = sqlc.arg('tenant_id') AND reverses_movement_id = ANY(sqlc.arg('ids')::uuid[]);

-- name: ListUndoneMovements :many
-- Movements reversed, or with a reversal waiting for approval.
SELECT m.reverses_movement_id
FROM   inventory.stock_movements m
WHERE  m.tenant_id = sqlc.arg('tenant_id') AND m.reverses_movement_id = ANY(sqlc.arg('ids')::uuid[])
UNION
SELECT r.reverses_movement_id
FROM   inventory.stock_change_requests r
WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.state = 'pending' AND r.reverses_movement_id = ANY(sqlc.arg('ids')::uuid[]);

-- name: ProductExistsForTenant :one
SELECT EXISTS (SELECT 1 FROM inventory.products WHERE tenant_id = $1 AND id = $2);

-- name: ListOutstandingReservationsForSource :many
-- Net outstanding reserved quantity per batch for an order (source_reference):
--   net = Σ reservation − Σ release
-- (Outbound rows are excluded — they reduce on-hand, not the reserved hold.)
-- Returns only batches still holding > 0, which doubles as the release/consume
-- idempotency signal: a fully-released or fully-consumed order yields zero rows
-- → the handler no-ops. product_id rides along for movement construction.
SELECT batch_id,
       product_id,
       COALESCE(SUM(
           CASE type
               WHEN 'reservation' THEN quantity
               WHEN 'release'     THEN -quantity
               ELSE 0
           END), 0)::bigint AS net_reserved
FROM   inventory.stock_movements
WHERE  tenant_id = $1
AND    source_reference = sqlc.arg(source_reference)
GROUP  BY batch_id, product_id
HAVING COALESCE(SUM(
           CASE type
               WHEN 'reservation' THEN quantity
               WHEN 'release'     THEN -quantity
               ELSE 0
           END), 0) > 0;

-- name: CountUnsellableBatchesHeldByOrder :one
-- How many batches the order still holds units on that may not be sold on the
-- business day: the batch is blocked, or expiry_date is before min_sellable, the first
-- expiry the company's no-sale window still allows (batch.SaleWindow). Held = Σ reservation − Σ release > 0, the same
-- rule as ListOutstandingReservationsForSource. Orders asks this before it lets
-- an order be packed or invoiced: nothing leaves inside the no-sale window.
SELECT count(*)::bigint
FROM   inventory.batches b
WHERE  b.tenant_id = $1
AND    (b.expiry_date < sqlc.arg(min_sellable)::date OR b.blocked_at IS NOT NULL)
AND    b.id IN (
           SELECT m.batch_id
           FROM   inventory.stock_movements m
           WHERE  m.tenant_id = $1
           AND    m.source_reference = sqlc.arg(source_reference)
           GROUP  BY m.batch_id
           HAVING COALESCE(SUM(
                      CASE m.type
                          WHEN 'reservation' THEN m.quantity
                          WHEN 'release'     THEN -m.quantity
                          ELSE 0
                      END), 0) > 0
       );

-- name: FirstHeldBatchMissingForInvoice :many
-- A batch the order still holds units on that misses a field the invoice prints (an imported batch),
-- and that field: its batch number (owner 2026-12-14), else its printed MRP (the invoice checks the sale
-- rate against it, Ruling 9). Orders asks this before it issues the invoice. Held is the rule of
-- CountUnsellableBatchesHeldByOrder. At most one row, a missing number first, then the lowest batch number,
-- so the answer is stable.
SELECT b.id, COALESCE(b.batch_number, b.source_key, '')::text AS batch_number,
       (CASE WHEN b.batch_number IS NULL THEN 'batch_number' ELSE 'mrp' END)::text AS missing_field
FROM   inventory.batches b
WHERE  b.tenant_id = $1
AND    (b.batch_number IS NULL OR b.mrp_paise IS NULL)
AND    b.id IN (
           SELECT m.batch_id
           FROM   inventory.stock_movements m
           WHERE  m.tenant_id = $1
           AND    m.source_reference = sqlc.arg(source_reference)
           GROUP  BY m.batch_id
           HAVING COALESCE(SUM(
                      CASE m.type
                          WHEN 'reservation' THEN m.quantity
                          WHEN 'release'     THEN -m.quantity
                          ELSE 0
                      END), 0) > 0
       )
ORDER  BY b.batch_number IS NOT NULL, b.batch_number, b.id
LIMIT  1;

-- name: ListPickingLinesForOrder :many
-- What to take off the shelf for an order: the units it holds now (the rule of
-- ListOutstandingReservationsForSource), per batch, by product name then first expiry.
SELECT p.name AS product_name,
       COALESCE(b.batch_number, b.source_key, '')::text AS batch_number,
       b.expiry_date,
       held.quantity
FROM  (SELECT m.batch_id,
              SUM(CASE m.type WHEN 'reservation' THEN m.quantity WHEN 'release' THEN -m.quantity ELSE 0 END)::bigint AS quantity
       FROM   inventory.stock_movements m
       WHERE  m.tenant_id = $1 AND m.source_reference = sqlc.arg(source_reference)
       GROUP  BY m.batch_id) held
JOIN   inventory.batches  b ON b.tenant_id = $1 AND b.id = held.batch_id
JOIN   inventory.products p ON p.tenant_id = $1 AND p.id = b.product_id
WHERE  held.quantity > 0
ORDER  BY p.name, b.expiry_date, batch_number, b.id;
