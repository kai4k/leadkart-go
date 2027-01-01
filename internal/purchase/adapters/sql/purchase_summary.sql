-- Purchase module — the reads behind the Purchase summary (and, through it, the Home facts for the
-- owner, the office and accounts). Read-only, tenant-scoped by RLS and by the tenant_id predicate. Each
-- statement reads only the OPEN part of its table (orders awaiting goods, receipts not fully billed,
-- bills with something outstanding), never the history.

-- name: PurchaseOrderCounts :one
-- Orders awaiting goods, how many are late (expected before today) and how many are due today.
SELECT (count(*))::bigint AS awaiting,
       (count(*) FILTER (WHERE expected_on < sqlc.arg('today')::date))::bigint AS late,
       (count(*) FILTER (WHERE expected_on = sqlc.arg('today')::date))::bigint AS due_today
FROM   purchase.purchase_orders
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    state IN ('placed', 'part_received');

-- name: AwaitingOrderRows :many
-- The orders awaiting goods, the earliest expected first (the late ones lead; orders with no date last).
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.state, o.expected_on, o.total_paise, o.created_at
FROM   purchase.purchase_orders o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.state IN ('placed', 'part_received')
ORDER  BY o.expected_on ASC NULLS LAST, o.id
LIMIT  sqlc.arg('row_limit');

-- name: ReceiptsToBillCount :one
SELECT (count(*))::bigint AS to_bill
FROM   purchase.goods_receipts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    status = 'received'
AND    billing IN ('unbilled', 'part_billed');

-- name: BillsHeldCount :one
SELECT (count(*))::bigint AS held
FROM   purchase.bills
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    review = 'needs_review'
AND    outstanding_paise > 0;

-- name: MaterialsBelowReorderCount :one
SELECT (count(*))::bigint AS below_reorder
FROM   purchase.materials
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    is_active
AND    reorder_level > 0
AND    quantity_on_hand <= reorder_level;

-- name: DueBillRows :many
-- The bills to pay first: overdue and due within the window, the earliest due first. The open opening
-- payables (what was owed at the cut-over, migration 20261210040002) are among them, kind `opening_bill`
-- (their old number as invoice_no); each arm stops at the limit by its own payables index. The daily
-- due-bill alert (DueBillAlertRows) reads bills only.
SELECT b.kind, b.id, b.number_seq, b.supplier_id, s.name AS supplier_name, b.invoice_no, b.bill_date, b.due_on, b.review, b.total_paise,
       b.outstanding_paise,
       (sqlc.arg('today')::date - b.due_on)::integer AS days_past_due
FROM (
    (SELECT 'bill'::text AS kind, bb.id, bb.number_seq, bb.supplier_id, bb.invoice_no, bb.bill_date, bb.due_on, bb.review, bb.total_paise, bb.outstanding_paise
    FROM   purchase.bills bb
    WHERE  bb.tenant_id = sqlc.arg('tenant_id') AND bb.outstanding_paise > 0 AND bb.due_on <= sqlc.arg('soon')::date
    ORDER  BY bb.due_on, bb.id
    LIMIT  sqlc.arg('row_limit'))
    UNION ALL
    (SELECT 'opening_bill'::text, o.id, 0::bigint, o.supplier_id, o.number, o.bill_date, o.due_on, 'ok'::text,
            COALESCE(o.bill_amount_paise, o.open_paise), o.outstanding_paise
    FROM   purchase.opening_payables o
    WHERE  o.tenant_id = sqlc.arg('tenant_id') AND o.outstanding_paise > 0 AND o.due_on <= sqlc.arg('soon')::date
    ORDER  BY o.due_on, o.id
    LIMIT  sqlc.arg('row_limit'))
) b
JOIN   purchase.suppliers s ON s.id = b.supplier_id
ORDER  BY b.due_on, b.id
LIMIT  sqlc.arg('row_limit');

-- name: ListTenantsWithOpenPurchaseWork :many
-- The daily scan's companies: those with an open order (idx_purchase_po_awaiting), an unpaid bill
-- (idx_purchase_bills_payables), an open opening payable (preflight M4) or an open job-work challan. Read as
-- the platform.
SELECT DISTINCT tenant_id FROM purchase.purchase_orders WHERE state IN ('placed', 'part_received')
UNION
SELECT DISTINCT tenant_id FROM purchase.bills WHERE outstanding_paise > 0
UNION
SELECT DISTINCT tenant_id FROM purchase.opening_payables WHERE outstanding_paise > 0
UNION
SELECT DISTINCT tenant_id FROM purchase.jobwork_challans WHERE state = 'open';

-- name: LateOrderAlertRows :many
-- The daily scan: open orders past their expected date (idx_purchase_po_awaiting).
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.expected_on
FROM   purchase.purchase_orders o
JOIN   purchase.suppliers s ON s.id = o.supplier_id
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.state IN ('placed', 'part_received')
AND    o.expected_on < sqlc.arg('today')::date
ORDER  BY o.expected_on, o.id;

-- name: DueBillAlertRows :many
-- The daily scan: what is owed and due by the window's end, overdue included: the bills with money owed
-- (idx_purchase_bills_payables) and the open opening payables (idx_purchase_opening_payables_payables;
-- preflight M4: the old books' open bills are reminded of too), kind `bill` or `opening_bill` (an opening
-- has no LeadKart number, 0, and its old number as invoice_no). An opening without a number carries its
-- kind (opening_kind: bill or difference; '' otherwise) and every row its bill date and what stands to the
-- company's credit with the supplier, exactly the supplier balance's on_account_paise
-- (purchase.supplier_on_account_paise; lane OA round 1, review N-1): the alert names a numberless bill by
-- its date and says how much credit with the supplier is not yet applied.
SELECT p.kind, p.id, p.number_seq, p.supplier_id, s.name AS supplier_name, p.invoice_no, p.due_on, p.outstanding_paise,
       p.opening_kind, p.bill_date,
       purchase.supplier_on_account_paise(sqlc.arg('tenant_id'), p.supplier_id)::bigint AS supplier_on_account_paise
FROM (
    SELECT 'bill'::text AS kind, b.id, b.number_seq, b.supplier_id, b.invoice_no, b.due_on, b.outstanding_paise,
           ''::text AS opening_kind, b.bill_date
    FROM   purchase.bills b
    WHERE  b.tenant_id = sqlc.arg('tenant_id') AND b.outstanding_paise > 0 AND b.due_on <= sqlc.arg('until')::date
    UNION ALL
    SELECT 'opening_bill'::text, o.id, 0::bigint, o.supplier_id, o.number, o.due_on, o.outstanding_paise,
           CASE WHEN o.number = '' THEN o.kind ELSE '' END, o.bill_date
    FROM   purchase.opening_payables o
    WHERE  o.tenant_id = sqlc.arg('tenant_id') AND o.outstanding_paise > 0 AND o.due_on <= sqlc.arg('until')::date
) p
JOIN   purchase.suppliers s ON s.id = p.supplier_id
ORDER  BY p.due_on, p.id;


-- name: InsertPurchaseAlertEmission :execrows
INSERT INTO purchase.alert_emissions (tenant_id, kind, subject_id, emission_key, emitted_on)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT DO NOTHING;

-- name: MaterialsBelowReorder :many
-- Reorder suggestions: active packing material under its reorder level once what is on order
-- (on_order_ids[i] has on_order_qty[i]) is counted, the lowest first: a covered item takes no slot.
SELECT id, name, quantity_on_hand, reorder_level
FROM   purchase.materials
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    is_active
AND    reorder_level > 0
AND    quantity_on_hand
       + COALESCE((sqlc.arg('on_order_qty')::bigint[])[array_position(sqlc.arg('on_order_ids')::uuid[], id)], 0)
       < reorder_level
ORDER  BY quantity_on_hand - reorder_level, id
LIMIT  sqlc.arg('row_limit');

-- name: OpenOrderQuantities :many
-- Reorder suggestions: what is on order and not yet received, per item of one kind, over the open orders
-- only (placed or part received: idx_purchase_po_awaiting).
SELECT (l.e ->> 'item_id')::text AS item_id,
       (sum(greatest((l.e ->> 'ordered_qty')::bigint - (l.e ->> 'received_qty')::bigint, 0)))::bigint AS open_qty
FROM   purchase.purchase_orders o
CROSS  JOIN LATERAL jsonb_array_elements(o.lines) AS l(e)
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.state IN ('placed', 'part_received')
AND    (l.e ->> 'kind') = sqlc.arg('kind')::text
GROUP  BY 1;

-- name: LastPurchasesOfItems :many
-- Reorder suggestions: the last purchase of each item (its supplier, rate and date), by primary key.
SELECT l.item_id, l.supplier_id, s.name AS supplier_name, l.rate_paise, l.received_on
FROM   purchase.item_last_purchases l
JOIN   purchase.suppliers s ON s.id = l.supplier_id
WHERE  l.tenant_id = sqlc.arg('tenant_id')
AND    l.kind = sqlc.arg('kind')::text
AND    l.item_id = ANY (sqlc.arg('item_ids')::uuid[]);

-- name: UpsertItemLastPurchase :exec
-- A receipt's accepted line becomes the item's last purchase unless a later-dated one is already recorded.
INSERT INTO purchase.item_last_purchases (tenant_id, kind, item_id, supplier_id, rate_paise, received_on, goods_receipt_id,
                                          version, updated_at, created_by_membership_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, 0, $8, $9)
ON CONFLICT (tenant_id, kind, item_id) DO UPDATE
SET    supplier_id = EXCLUDED.supplier_id, rate_paise = EXCLUDED.rate_paise, received_on = EXCLUDED.received_on,
       goods_receipt_id = EXCLUDED.goods_receipt_id, version = purchase.item_last_purchases.version + 1,
       updated_at = EXCLUDED.updated_at, created_by_membership_id = EXCLUDED.created_by_membership_id
WHERE  EXCLUDED.received_on >= purchase.item_last_purchases.received_on;
