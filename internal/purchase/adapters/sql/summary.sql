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
SELECT o.id, o.number_seq, o.supplier_id, s.name AS supplier_name, o.expected_on, o.total_paise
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
-- The bills to pay first: overdue and due within the window, the earliest due first.
SELECT b.id, b.number_seq, b.supplier_id, s.name AS supplier_name, b.invoice_no, b.due_on, b.outstanding_paise,
       (sqlc.arg('today')::date - b.due_on)::integer AS days_past_due
FROM   purchase.bills b
JOIN   purchase.suppliers s ON s.id = b.supplier_id
WHERE  b.tenant_id = sqlc.arg('tenant_id')
AND    b.outstanding_paise > 0
AND    b.due_on <= sqlc.arg('soon')::date
ORDER  BY b.due_on, b.id
LIMIT  sqlc.arg('row_limit');
