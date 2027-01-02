-- orders_saga_stall.sql — the sagas waiting past their cutoff, one count per query.StallCause, each mirroring the read
-- that shows the record "waiting too long". Cross-tenant (platform scope): the leadkart.saga.stalled gauge reads
-- them.

-- name: CountStalledTokenPending :one
SELECT count(*)::bigint AS stalled FROM orders.receipts
WHERE  cancelled_at IS NULL AND earmark = 'pending'
  AND  COALESCE(token_requested_at, created_at) <= sqlc.arg(cutoff)::timestamptz;

-- name: CountStalledTokenHeld :one
-- A held token waits only from its order's invoice.
SELECT count(*)::bigint AS stalled FROM orders.receipts r
JOIN   orders.orders o ON o.tenant_id = r.tenant_id AND o.id = r.order_id
WHERE  r.cancelled_at IS NULL AND r.earmark = 'held' AND o.invoiced_at IS NOT NULL
  AND  GREATEST(o.invoiced_at, COALESCE(r.token_requested_at, r.created_at)) <= sqlc.arg(cutoff)::timestamptz;

-- name: CountStalledReceiptCancels :one
-- The order still names the cancelled receipt as its token and no outcome is recorded.
SELECT count(*)::bigint AS stalled FROM orders.receipts r
JOIN   orders.orders o ON o.tenant_id = r.tenant_id AND o.id = r.order_id AND o.token_receipt_id = r.id
WHERE  r.status = 'cancelled'
  AND  COALESCE(r.cancel_requested_at, r.cancelled_at, r.token_requested_at, r.created_at) <= sqlc.arg(cutoff)::timestamptz
  AND  NOT EXISTS (SELECT 1 FROM orders.receipt_order_effects e WHERE e.tenant_id = r.tenant_id AND e.receipt_id = r.id);

-- name: CountStalledCancelSettlements :one
-- shortcut: the three counts over orders.orders scan it; add partial indexes on the three request times when the
-- gauge read shows up in slow queries.
SELECT count(*)::bigint AS stalled FROM orders.orders o
WHERE  o.cancel_requested_at <= sqlc.arg(cutoff)::timestamptz
  AND  NOT EXISTS (SELECT 1 FROM orders.order_cancel_settlements s WHERE s.tenant_id = o.tenant_id AND s.order_id = o.id);

-- name: CountStalledStockReleases :one
SELECT count(*)::bigint AS stalled FROM orders.orders
WHERE  stock_release_requested_at <= sqlc.arg(cutoff)::timestamptz;

-- name: CountStalledStockReservations :one
SELECT count(*)::bigint AS stalled FROM orders.orders
WHERE  stock_state = 'awaiting' AND stock_requested_at <= sqlc.arg(cutoff)::timestamptz;

-- name: CountStalledReversals :one
SELECT count(*)::bigint AS stalled FROM orders.credit_note_restocks
WHERE  reversal_refusal IS NULL AND reversal_requested_at <= sqlc.arg(cutoff)::timestamptz;

-- name: CountStalledRestocks :one
SELECT count(*)::bigint AS stalled FROM orders.credit_note_restocks
WHERE  restocked_at IS NULL AND requested_at <= sqlc.arg(cutoff)::timestamptz;
