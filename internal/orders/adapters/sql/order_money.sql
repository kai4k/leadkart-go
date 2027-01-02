-- Orders module — the money on an order a cancel frees (apply credit plan 2 Task 9, F2/F3/F4): read in the caller's
-- transaction (a receipt cancel's money check under the customer's money lock, the order's step under the order's lock
-- and the customer's), so what the person is asked about and what the cancel settles are one read apart from nothing.
-- Each figure is a scalar sub-select on its own key or index, bounded by the one order.

-- name: GetOrderMoneyFacts :one
-- What the order's money stands at: its state; its invoice and whether that invoice's receivable has opened (the
-- receivables key (tenant_id, invoice_id), absent while orders.invoice_issued.v1 is on its way, F4) with the figures a
-- cancellation note works on; the money of its receipts still earmarked to it (pending or held, not cancelled: the
-- predicate of idx_orders_receipts_order_earmarked) and the newest day one was received; its payments net (refunds,
-- cheque returns and transfers out negative) and the newest moment money was paid (full: a cleared cheque's line); the newest
-- day credit was applied to its invoice. except_receipt_id leaves one receipt out of the earmarked figures (the receipt
-- being cancelled); NULL leaves none out. A row only when the order is there.
SELECT o.state,
       (o.invoice_id IS NOT NULL)::boolean AS invoiced,
       (rv.billed_paise IS NOT NULL)::boolean AS receivable_open,
       COALESCE(rv.billed_paise, 0)::bigint      AS billed_paise,
       COALESCE(rv.credited_paise, 0)::bigint    AS credited_paise,
       COALESCE(rv.written_off_paise, 0)::bigint AS written_off_paise,
       COALESCE(rv.outstanding_paise, 0)::bigint AS outstanding_paise,
       (SELECT COALESCE(SUM(r.amount_paise), 0)
        FROM   orders.receipts r
        WHERE  r.tenant_id = o.tenant_id AND r.order_id = o.id
        AND    r.earmark IN ('pending', 'held') AND r.cancelled_at IS NULL
        AND    (sqlc.narg('except_receipt_id')::uuid IS NULL OR r.id <> sqlc.narg('except_receipt_id')::uuid))::bigint AS earmarked_paise,
       (SELECT MAX(r.received_on)
        FROM   orders.receipts r
        WHERE  r.tenant_id = o.tenant_id AND r.order_id = o.id
        AND    r.earmark IN ('pending', 'held') AND r.cancelled_at IS NULL
        AND    (sqlc.narg('except_receipt_id')::uuid IS NULL OR r.id <> sqlc.narg('except_receipt_id')::uuid))::date AS newest_earmarked_on,
       (SELECT COALESCE(SUM(CASE WHEN p.kind IN ('refund', 'cheque_return', 'transfer_out') THEN -p.amount_paise ELSE p.amount_paise END), 0)
        FROM   orders.payments p
        WHERE  p.tenant_id = o.tenant_id AND p.order_id = o.id)::bigint AS net_payments_paise,
       (SELECT MAX(p.received_at)
        FROM   orders.payments p
        WHERE  p.tenant_id = o.tenant_id AND p.order_id = o.id AND p.kind = 'full')::timestamptz AS newest_payment_at,
       (SELECT MAX(a.applied_on)
        FROM   orders.credit_applications a
        WHERE  a.tenant_id = o.tenant_id AND a.target_id = o.invoice_id AND a.target_kind = 'invoice'
        AND    a.reverses_id IS NULL)::date AS newest_applied_on
FROM   orders.orders o
LEFT   JOIN LATERAL (SELECT x.billed_paise, x.credited_paise, x.written_off_paise, x.outstanding_paise
                     FROM   orders.receivables x
                     WHERE  x.tenant_id = o.tenant_id AND x.invoice_id = o.invoice_id
                     LIMIT  1) rv ON TRUE
WHERE  o.tenant_id = sqlc.arg('tenant_id')
AND    o.id        = sqlc.arg('order_id');

-- name: ListChequesInHandForOrder :many
-- The cheques allocated to the order that have not cleared yet, in hand or deposited (money coming, F3b): the order's
-- allocations through idx_orders_cheque_allocations_order, each cheque probed by its key (cheques_pkey, LIMIT 1: the key
-- is unique). A handful per order; the adapter sorts them by id.
SELECT k.id, k.cheque_number, k.amount_paise, k.state
FROM   orders.cheque_allocations a
CROSS  JOIN LATERAL (SELECT c.id, c.cheque_number, c.amount_paise, c.state
                     FROM   orders.cheques c
                     WHERE  c.tenant_id = a.tenant_id AND c.id = a.cheque_id
                     LIMIT  1) k
WHERE  a.tenant_id = sqlc.arg('tenant_id')
AND    a.order_id  = sqlc.arg('order_id')
AND    k.state IN ('in_hand', 'deposited');

-- name: ReceiptTokenLivePaise :one
-- What a token receipt still pays of its order's token, as a confirm reads it under the customer's money lock: its
-- amount while it is not cancelled and still earmarked to the order (pending: taken by the order, its hold on its way;
-- held; or applied), else 0. A probe of the receipt's key.
SELECT COALESCE((SELECT r.amount_paise
                 FROM   orders.receipts r
                 WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = sqlc.arg('receipt_id')
                 AND    r.cancelled_at IS NULL AND r.earmark IN ('pending', 'held', 'applied')), 0)::bigint AS live_paise;

-- name: ChequeTokenLivePaise :one
-- What a cleared cheque line still pays of its order's token, as a confirm reads it under the customer's money lock:
-- its full payment's amount while no cheque_return of the same cheque, order and presentation (the bounce after
-- clearance) reverses it. A probe of the payment's key, then one of uq_orders_payments_cheque_line_round for that line
-- (LIMIT 1: a lateral the planner keeps per line, never a scan of the company's returns). 0 when the payment is not a
-- cleared cheque line.
SELECT COALESCE((SELECT p.amount_paise
                 FROM   orders.payments p
                 LEFT   JOIN LATERAL (SELECT x.id
                                      FROM   orders.payments x
                                      WHERE  x.tenant_id = p.tenant_id AND x.cheque_id = p.cheque_id AND x.order_id = p.order_id
                                      AND    x.kind = 'cheque_return' AND x.cheque_presentation = p.cheque_presentation
                                      AND    x.correction_round = p.correction_round
                                      LIMIT  1) r ON TRUE
                 WHERE  p.tenant_id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('payment_id')
                 AND    p.kind = 'full' AND p.cheque_id IS NOT NULL
                 AND    r.id IS NULL), 0)::bigint AS live_paise;

-- name: IsPaymentReferenceTaken :one
-- Whether a payment of the company has the reference already, compared as stored (a cancel's refund reads it before any
-- lock, ruling C2): a probe of uq_orders_payments_reference_round, whose predicate the non-empty reference matches. A
-- reversed payment leaves its reference free.
SELECT EXISTS (SELECT 1
               FROM   orders.payments p
               WHERE  p.tenant_id = sqlc.arg('tenant_id')
               AND    p.external_reference = sqlc.arg('reference')::text
               AND    p.external_reference <> ''
               AND    NOT EXISTS (SELECT 1 FROM orders.payments v
                                  WHERE  v.tenant_id = p.tenant_id AND v.reverses_payment_id = p.id))::boolean AS taken;

-- name: GetReturnsAfterSettlement :one
-- What the bank returned on a cancelled order after its settlement (owner ruling, the late bounce): the cheque_return
-- payments recorded after the settlement's moment, through idx_orders_payments_tenant_order_received (the order's
-- payments); and the settlement's order_transfer receipt while it stands, through idx_orders_receipts_from_order (the order it came from)
-- at the settlement's moment (the transfer is written in the settlement's transaction with the same clock reading, so its
-- created_at is settled_at; a second of slack for the clock's rounding), only for a keep_as_advance settlement (joined by
-- its key; a refund or none never walks the receipts), one per settlement, judged standing outside the walk so it stays
-- on that index, the order's customer probed by orders_pkey (the customer and the moment are residual of the one or two receipts an order came from).
SELECT (SELECT COALESCE(SUM(p.amount_paise), 0)
        FROM   orders.payments p
        WHERE  p.tenant_id = sqlc.arg('tenant_id') AND p.order_id = sqlc.arg('order_id')
        AND    p.kind = 'cheque_return' AND p.recorded_at > sqlc.arg('settled_at')::timestamptz)::bigint AS returned_paise,
       (SELECT r.id
        FROM   orders.orders o
        JOIN   orders.order_cancel_settlements s ON s.tenant_id = o.tenant_id AND s.order_id = o.id AND s.money = 'keep_as_advance'
        CROSS  JOIN LATERAL (SELECT x.id, x.cancelled_at
                             FROM   orders.receipts x
                             WHERE  x.tenant_id = o.tenant_id AND x.from_order_id = o.id
                             AND    x.customer_lead_id = o.customer_lead_id
                             AND    x.created_at BETWEEN sqlc.arg('settled_at')::timestamptz AND sqlc.arg('settled_at')::timestamptz + interval '1 second'
                             LIMIT  1) r
        WHERE  o.tenant_id = sqlc.arg('tenant_id') AND o.id = sqlc.arg('order_id')
        AND    r.cancelled_at IS NULL)::uuid AS transfer_receipt_id;

-- name: SumChequesInHandAllocatedToOrder :one
-- The order's share of the cheques that have not cleared yet, in hand or deposited, as the dispatch gate counts it: the
-- order's allocations through idx_orders_cheque_allocations_order, each one's cheque state by a sub-select on its key
-- (cheques_pkey), not a join (see RefreshReceivable).
SELECT COALESCE(SUM(a.amount_paise), 0)::bigint AS total_paise
FROM   orders.cheque_allocations a
WHERE  a.tenant_id = sqlc.arg('tenant_id')
AND    a.order_id  = sqlc.arg('order_id')
AND    (SELECT k.state FROM orders.cheques k
        WHERE  k.tenant_id = a.tenant_id AND k.id = a.cheque_id) IN ('in_hand', 'deposited');
