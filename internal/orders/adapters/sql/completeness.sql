-- name: CompletenessOpeningReceivableCounts :one
-- GET /data-completeness (lane OA round 1): the company's open opening receivables (what its customers
-- still owe from the old books, after the cover of their opening credits: the rows GET /orders/receivables
-- lists) and the bills among them imported without a number (the rows its ?missing=bill_number opens).
-- The rows are ListReceivablesPage's with ?missing=bill_number: open after the cover, an opening without a
-- number whose entry is a bill. That query writes the kind as "not a difference", the same rows on open
-- receivables (an on-account receipt is a credit, never open); here it is the entry's own kind = 'bill',
-- mirroring OpeningReceivable.MissingFields (a bill, number ''). TestCompletenessCounts_Orders_MatchTheDomain
-- holds the counts equal to the domain. The cover (orders.opening_cover) is read
-- once per customer with an open opening, not per row.
WITH open AS (
    SELECT r.document_id, r.customer_lead_id, r.outstanding_paise
    FROM   orders.receivables r
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    r.document_kind = 'opening'
    AND    r.outstanding_paise >= 1
), cover AS (
    SELECT oc.document_id, oc.applied_paise
    FROM   (SELECT DISTINCT customer_lead_id FROM open) c
    CROSS  JOIN LATERAL orders.opening_cover(sqlc.arg('tenant_id'), c.customer_lead_id) AS oc(document_id, applied_paise)
)
SELECT count(*)::bigint AS records,
       count(*) FILTER (WHERE o.kind = 'bill' AND o.number = '')::bigint AS incomplete
FROM   open n
JOIN   orders.opening_receivables o ON o.tenant_id = sqlc.arg('tenant_id') AND o.id = n.document_id
LEFT   JOIN cover c ON c.document_id = n.document_id
WHERE  n.outstanding_paise - COALESCE(c.applied_paise, 0) >= 1;
