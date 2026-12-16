-- The stall counts of Purchase's two sagas (design X4E §6): the documents still pending whose request to
-- Inventory was last sent at or before the cutoff. Read as the platform (every company at once) by the
-- worker's leadkart.saga.stalled gauge, each from its partial index of pending documents
-- (migration 20261219100002).

-- name: CountStalledGoodsReceipts :one
SELECT count(*)::bigint AS stalled
FROM   purchase.goods_receipts
WHERE  status = 'pending' AND requested_at <= sqlc.arg(cutoff)::timestamptz;

-- name: CountStalledDebitNotes :one
SELECT count(*)::bigint AS stalled
FROM   purchase.debit_notes
WHERE  status = 'pending' AND requested_at <= sqlc.arg(cutoff)::timestamptz;
