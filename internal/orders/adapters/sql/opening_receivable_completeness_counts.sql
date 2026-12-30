-- name: CompletenessOpeningReceivableCounts :one
-- GET /data-completeness (lane OA round 1): the company's open opening receivables (what its customers
-- still owe from the old books: the rows GET /orders/receivables lists) and the bills among them imported
-- without a number (the rows its ?missing=bill_number opens). Open is the stored settlement (plan 2 Task 11):
-- a bill the customer's applied credit cleared is not open; an unapplied credit clears nothing.
-- The rows are ListReceivablesPage's with ?missing=bill_number: open, an opening without a number whose entry is
-- a bill. That query writes the kind as "not a difference", the same rows on open receivables (an on-account
-- receipt is a credit, never open); here it is the entry's own kind = 'bill', mirroring
-- OpeningReceivable.MissingFields (a bill, number ''). TestCompletenessCounts_Orders_MatchTheDomain holds the
-- counts equal to the domain.
SELECT count(*)::bigint AS records,
       count(*) FILTER (WHERE o.kind = 'bill' AND o.number = '')::bigint AS incomplete
FROM   orders.receivables r
JOIN   orders.opening_receivables o ON o.tenant_id = sqlc.arg('tenant_id') AND o.id = r.document_id
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.document_kind = 'opening'
AND    r.outstanding_paise >= 1;
