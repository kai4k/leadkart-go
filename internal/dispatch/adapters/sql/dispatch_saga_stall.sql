-- The stall count of the dispatch saga (design X4E §2, §6): the notes still dispatching whose request to Orders
-- was last sent at or before the cutoff. Read as the platform (every company at once) by the worker's
-- leadkart.saga.stalled gauge, from the partial index of dispatching notes (migration 20261220020002).

-- name: CountStalledDispatches :one
SELECT count(*)::bigint AS stalled
FROM   dispatch.consignment_notes
WHERE  status = 'dispatching' AND dispatch_requested_at <= sqlc.arg(cutoff)::timestamptz;
