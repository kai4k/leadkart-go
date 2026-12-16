-- Dispatch module — the latest reopen of each order (apply credit plan 2 T8, F7). Tenant scoping is enforced by RLS.

-- name: LockOrderNotes :exec
-- The order's note lock (consignmentnote.OrderNotesLocker): every writer that decides an order's note by its recorded
-- facts takes it first, so each sees what the other committed. A transaction-scoped advisory lock on (tenant, order):
-- there may be no note and no reopen row yet. Lock order: this lock, then the note row.
SELECT pg_advisory_xact_lock(hashtextextended('dispatch.order_notes:' || sqlc.arg('tenant_id')::text || ':' || sqlc.arg('order_id')::text, 0));

-- name: UpsertOrderReopen :exec
-- Records a reopen of the order, keeping the later of it and the one already recorded.
INSERT INTO dispatch.order_reopens (tenant_id, order_id, reopened_at, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('order_id'), sqlc.arg('reopened_at'), sqlc.arg('created_by_membership_id'))
ON CONFLICT (tenant_id, order_id) DO UPDATE SET reopened_at = EXCLUDED.reopened_at
WHERE dispatch.order_reopens.reopened_at < EXCLUDED.reopened_at;

-- name: GetOrderReopen :one
-- The latest recorded reopen of the order (a primary-key probe): NULL when it was never reopened (the aggregate answers
-- one row either way).
SELECT max(reopened_at)::timestamptz AS reopened_at
FROM   dispatch.order_reopens
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    order_id  = sqlc.arg('order_id');
