-- Dispatch module — the note list by dispatched or expected delivery for a lead-bound caller and for a docket
-- search. They answer the keys only (ListConsignmentNotesByIDs reads the rows). A note without the date sorts
-- last: COALESCE puts it at the far end of the order, the expression the lead indexes hold.

-- name: ListConsignmentNoteKeysByDispatchedOfLeads :many
-- Each lead's first notes in the order, at most a page of them, then the page of those.
SELECT k.id, k.at
FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS lead_id) l
CROSS  JOIN LATERAL (
         SELECT c.id, c.dispatched_at AS at, COALESCE(c.dispatched_at, '-infinity'::timestamptz) AS sort_at
         FROM   dispatch.consignment_notes c
         WHERE  c.tenant_id = sqlc.arg('tenant_id')
         AND    c.customer_lead_id = l.lead_id
         AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR c.status = ANY(sqlc.arg('statuses')::text[]))
         AND    (cardinality(sqlc.arg('carriers')::text[]) = 0 OR c.carrier_name = ANY(sqlc.arg('carriers')::text[]))
         AND    (cardinality(sqlc.arg('failure_reasons')::text[]) = 0 OR c.failure_reason = ANY(sqlc.arg('failure_reasons')::text[]) OR c.dispatch_failure_code = ANY(sqlc.arg('failure_reasons')::text[]))

         AND    (sqlc.arg('eway')::text = '' OR CASE sqlc.arg('eway')::text WHEN 'recorded' THEN c.eway_bill_number IS NOT NULL ELSE c.eway_bill_number IS NULL AND c.eway_value_paise > 5000000 END)
         AND    (sqlc.narg('created_from')::timestamptz IS NULL OR c.created_at >= sqlc.narg('created_from')::timestamptz)
         AND    (sqlc.narg('created_before')::timestamptz IS NULL OR c.created_at < sqlc.narg('created_before')::timestamptz)
         AND    (sqlc.narg('dispatched_from')::timestamptz IS NULL OR c.dispatched_at >= sqlc.narg('dispatched_from')::timestamptz)
         AND    (sqlc.narg('dispatched_before')::timestamptz IS NULL OR c.dispatched_at < sqlc.narg('dispatched_before')::timestamptz)
         AND    (sqlc.narg('docket')::text IS NULL
                 OR (c.docket_number_key >= lower(sqlc.narg('docket')::text) AND c.docket_number_key < lower(sqlc.narg('docket')::text) || chr(1114111)))
         AND    (COALESCE(c.dispatched_at, '-infinity'::timestamptz), c.id) < (sqlc.arg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
         ORDER  BY COALESCE(c.dispatched_at, '-infinity'::timestamptz) DESC, c.id DESC
         LIMIT  sqlc.arg('row_limit')) k
ORDER  BY k.sort_at DESC, k.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListConsignmentNoteKeysByDispatchedOfDocket :many
-- The docket's matches (ListConsignmentNotesPageOfDocket's read), then the other filters and the page.
SELECT c.id, c.dispatched_at AS at
FROM  (SELECT id, status, carrier_name, failure_reason, dispatch_failure_code, created_at, dispatched_at, expected_delivery_at, eway_bill_number, eway_value_paise
       FROM   dispatch.consignment_notes
       WHERE  tenant_id = sqlc.arg('tenant_id')
       AND    docket_number_key >= lower(sqlc.arg('docket')::text)
       AND    docket_number_key < lower(sqlc.arg('docket')::text) || chr(1114111)
       LIMIT  sqlc.arg('match_cap')) c
WHERE  (cardinality(sqlc.arg('statuses')::text[]) = 0 OR c.status = ANY(sqlc.arg('statuses')::text[]))
AND    (cardinality(sqlc.arg('carriers')::text[]) = 0 OR c.carrier_name = ANY(sqlc.arg('carriers')::text[]))
AND    (cardinality(sqlc.arg('failure_reasons')::text[]) = 0 OR c.failure_reason = ANY(sqlc.arg('failure_reasons')::text[]) OR c.dispatch_failure_code = ANY(sqlc.arg('failure_reasons')::text[]))

AND    (sqlc.arg('eway')::text = '' OR CASE sqlc.arg('eway')::text WHEN 'recorded' THEN c.eway_bill_number IS NOT NULL ELSE c.eway_bill_number IS NULL AND c.eway_value_paise > 5000000 END)
AND    (sqlc.narg('created_from')::timestamptz IS NULL OR c.created_at >= sqlc.narg('created_from')::timestamptz)
AND    (sqlc.narg('created_before')::timestamptz IS NULL OR c.created_at < sqlc.narg('created_before')::timestamptz)
AND    (sqlc.narg('dispatched_from')::timestamptz IS NULL OR c.dispatched_at >= sqlc.narg('dispatched_from')::timestamptz)
AND    (sqlc.narg('dispatched_before')::timestamptz IS NULL OR c.dispatched_at < sqlc.narg('dispatched_before')::timestamptz)
AND    (COALESCE(c.dispatched_at, '-infinity'::timestamptz), c.id) < (sqlc.arg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY COALESCE(c.dispatched_at, '-infinity'::timestamptz) DESC, c.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListConsignmentNoteKeysByExpectedOfLeads :many
-- Each lead's first notes in the order, at most a page of them, then the page of those.
SELECT k.id, k.at
FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS lead_id) l
CROSS  JOIN LATERAL (
         SELECT c.id, c.expected_delivery_at AS at, COALESCE(c.expected_delivery_at, 'infinity'::timestamptz) AS sort_at
         FROM   dispatch.consignment_notes c
         WHERE  c.tenant_id = sqlc.arg('tenant_id')
         AND    c.customer_lead_id = l.lead_id
         AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR c.status = ANY(sqlc.arg('statuses')::text[]))
         AND    (cardinality(sqlc.arg('carriers')::text[]) = 0 OR c.carrier_name = ANY(sqlc.arg('carriers')::text[]))
         AND    (cardinality(sqlc.arg('failure_reasons')::text[]) = 0 OR c.failure_reason = ANY(sqlc.arg('failure_reasons')::text[]) OR c.dispatch_failure_code = ANY(sqlc.arg('failure_reasons')::text[]))

         AND    (sqlc.arg('eway')::text = '' OR CASE sqlc.arg('eway')::text WHEN 'recorded' THEN c.eway_bill_number IS NOT NULL ELSE c.eway_bill_number IS NULL AND c.eway_value_paise > 5000000 END)
         AND    (sqlc.narg('created_from')::timestamptz IS NULL OR c.created_at >= sqlc.narg('created_from')::timestamptz)
         AND    (sqlc.narg('created_before')::timestamptz IS NULL OR c.created_at < sqlc.narg('created_before')::timestamptz)
         AND    (sqlc.narg('dispatched_from')::timestamptz IS NULL OR c.dispatched_at >= sqlc.narg('dispatched_from')::timestamptz)
         AND    (sqlc.narg('dispatched_before')::timestamptz IS NULL OR c.dispatched_at < sqlc.narg('dispatched_before')::timestamptz)
         AND    (sqlc.narg('docket')::text IS NULL
                 OR (c.docket_number_key >= lower(sqlc.narg('docket')::text) AND c.docket_number_key < lower(sqlc.narg('docket')::text) || chr(1114111)))
         AND    (COALESCE(c.expected_delivery_at, 'infinity'::timestamptz), c.id) > (sqlc.arg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
         ORDER  BY COALESCE(c.expected_delivery_at, 'infinity'::timestamptz) ASC, c.id ASC
         LIMIT  sqlc.arg('row_limit')) k
ORDER  BY k.sort_at ASC, k.id ASC
LIMIT  sqlc.arg('row_limit');

-- name: ListConsignmentNoteKeysByExpectedOfDocket :many
-- The docket's matches (ListConsignmentNotesPageOfDocket's read), then the other filters and the page.
SELECT c.id, c.expected_delivery_at AS at
FROM  (SELECT id, status, carrier_name, failure_reason, dispatch_failure_code, created_at, dispatched_at, expected_delivery_at, eway_bill_number, eway_value_paise
       FROM   dispatch.consignment_notes
       WHERE  tenant_id = sqlc.arg('tenant_id')
       AND    docket_number_key >= lower(sqlc.arg('docket')::text)
       AND    docket_number_key < lower(sqlc.arg('docket')::text) || chr(1114111)
       LIMIT  sqlc.arg('match_cap')) c
WHERE  (cardinality(sqlc.arg('statuses')::text[]) = 0 OR c.status = ANY(sqlc.arg('statuses')::text[]))
AND    (cardinality(sqlc.arg('carriers')::text[]) = 0 OR c.carrier_name = ANY(sqlc.arg('carriers')::text[]))
AND    (cardinality(sqlc.arg('failure_reasons')::text[]) = 0 OR c.failure_reason = ANY(sqlc.arg('failure_reasons')::text[]) OR c.dispatch_failure_code = ANY(sqlc.arg('failure_reasons')::text[]))

AND    (sqlc.arg('eway')::text = '' OR CASE sqlc.arg('eway')::text WHEN 'recorded' THEN c.eway_bill_number IS NOT NULL ELSE c.eway_bill_number IS NULL AND c.eway_value_paise > 5000000 END)
AND    (sqlc.narg('created_from')::timestamptz IS NULL OR c.created_at >= sqlc.narg('created_from')::timestamptz)
AND    (sqlc.narg('created_before')::timestamptz IS NULL OR c.created_at < sqlc.narg('created_before')::timestamptz)
AND    (sqlc.narg('dispatched_from')::timestamptz IS NULL OR c.dispatched_at >= sqlc.narg('dispatched_from')::timestamptz)
AND    (sqlc.narg('dispatched_before')::timestamptz IS NULL OR c.dispatched_at < sqlc.narg('dispatched_before')::timestamptz)
AND    (COALESCE(c.expected_delivery_at, 'infinity'::timestamptz), c.id) > (sqlc.arg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY COALESCE(c.expected_delivery_at, 'infinity'::timestamptz) ASC, c.id ASC
LIMIT  sqlc.arg('row_limit');
