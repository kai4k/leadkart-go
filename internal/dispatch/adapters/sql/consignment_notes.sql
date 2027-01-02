-- Dispatch module — ConsignmentNote queries. Per ADR 0063.
-- Tenant scoping is enforced by RLS (the adapter binds app.tenant_id via the
-- transactor); WHERE clauses key on id / order_id only.

-- name: InsertConsignmentNote :exec
INSERT INTO dispatch.consignment_notes (
    id, tenant_id, order_id, status, carrier_name, docket_number,
    box_count, weight_grams, expected_delivery_at,
    dispatched_at, in_transit_at, delivered_at, failed_at, failure_reason,
    created_at, created_by_membership_id, customer_lead_id, packed_at, withdrawn_at,
    invoice_number, eway_value_paise
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9,
    $10, $11, $12, $13, $14,
    $15, $16, $17, $18, $19,
    (SELECT i.invoice_number FROM dispatch.order_invoices i WHERE i.tenant_id = $2 AND i.order_id = $3),
    (SELECT i.eway_value_paise FROM dispatch.order_invoices i WHERE i.tenant_id = $2 AND i.order_id = $3)
);

-- name: GetConsignmentNoteByID :one
SELECT id, tenant_id, order_id, status, carrier_name, docket_number,
       box_count, weight_grams, expected_delivery_at,
       dispatched_at, in_transit_at, delivered_at, failed_at, failure_reason,
       created_at, created_by_membership_id, customer_lead_id,
       dispatch_attempt_id, dispatch_requested_at, dispatch_requested_by, dispatch_failure_code, dispatch_failed_at,
       packed_at, withdrawn_at,
       pending_repack_packed_at, pending_repack_carrier_name, pending_repack_box_count, pending_repack_weight_grams,
       pending_repack_expected_delivery_at, pending_repack_by_membership_id, docket_number_key, invoice_number, eway_value_paise, eway_bill_number, eway_bill_date, eway_valid_until, vehicle_number, transporter_id, transporter_name, eway_recorded_at, eway_recorded_by, version, correction_reason
FROM   dispatch.consignment_notes
WHERE  id = $1;

-- name: GetConsignmentNoteByOrderID :one
SELECT id, tenant_id, order_id, status, carrier_name, docket_number,
       box_count, weight_grams, expected_delivery_at,
       dispatched_at, in_transit_at, delivered_at, failed_at, failure_reason,
       created_at, created_by_membership_id, customer_lead_id,
       dispatch_attempt_id, dispatch_requested_at, dispatch_requested_by, dispatch_failure_code, dispatch_failed_at,
       packed_at, withdrawn_at,
       pending_repack_packed_at, pending_repack_carrier_name, pending_repack_box_count, pending_repack_weight_grams,
       pending_repack_expected_delivery_at, pending_repack_by_membership_id, docket_number_key, invoice_number, eway_value_paise, eway_bill_number, eway_bill_date, eway_valid_until, vehicle_number, transporter_id, transporter_name, eway_recorded_at, eway_recorded_by, version, correction_reason
FROM   dispatch.consignment_notes
WHERE  order_id = $1;

-- name: ListConsignmentNotesPageOfLeads :many
-- The note list (C-3) of a restricted caller (own or team orders scope, ADR 0076 N-9): only the notes
-- whose order's customer lead is one of the scope's leads (RG2-I2). The lead ids are the ones the
-- orders lists bind (bounded by the scope, never by the company's order history), and the note keeps
-- its order's lead in customer_lead_id, so no order id is read or bound. Same keyset and filters
-- as the company walks (consignment_note_walks.sql). Each lead's newest notes are read through idx_cn_tenant_lead_created,
-- at most a page of them (a LATERAL with LIMIT), and the page is the newest of those: the read is bounded
-- by the scope under a custom and a generic plan alike, never a walk of the company's keyset filtered by
-- lead, which a generic plan priced as a few rows beside a tail of small companies and which reads the
-- company's history until the scope's notes fill the page (lane ST). DISTINCT keeps "= ANY"'s de-duplication.
-- The cost of that bound (lane ST fix round 1, measured): a page reads up to row_limit notes of every lead
-- below the cursor, at most row_limit x |leads|. A rep's 40 leads: 320 notes, 446 buffers, under 1 ms. A dense
-- team of 3,000 leads (about 8 notes each, most of a 5,000-lead company): 24,000 notes, 33,000 buffers, 26 ms
-- per page, where the old custom plan walked the company's keyset 51 rows (5 buffers). Teams of thousands of
-- leads are a follow-up (for example the keyset walk when the scope is most of the company).
SELECT n.id, n.tenant_id, n.order_id, n.status, n.carrier_name, n.docket_number,
       n.box_count, n.weight_grams, n.expected_delivery_at,
       n.dispatched_at, n.in_transit_at, n.delivered_at, n.failed_at, n.failure_reason,
       n.created_at, n.created_by_membership_id, n.customer_lead_id,
       n.dispatch_attempt_id, n.dispatch_requested_at, n.dispatch_requested_by, n.dispatch_failure_code, n.dispatch_failed_at,
       n.packed_at, n.withdrawn_at,
       n.pending_repack_packed_at, n.pending_repack_carrier_name, n.pending_repack_box_count, n.pending_repack_weight_grams,
       n.pending_repack_expected_delivery_at, n.pending_repack_by_membership_id, n.docket_number_key, n.invoice_number, n.eway_value_paise, n.eway_bill_number, n.eway_bill_date, n.eway_valid_until, n.vehicle_number, n.transporter_id, n.transporter_name, n.eway_recorded_at, n.eway_recorded_by, n.version, n.correction_reason
FROM   (SELECT DISTINCT unnest(sqlc.arg('lead_ids')::uuid[]) AS lead_id) l
CROSS  JOIN LATERAL (
         SELECT c.id, c.tenant_id, c.order_id, c.status, c.carrier_name, c.docket_number,
                c.box_count, c.weight_grams, c.expected_delivery_at,
                c.dispatched_at, c.in_transit_at, c.delivered_at, c.failed_at, c.failure_reason,
                c.created_at, c.created_by_membership_id, c.customer_lead_id,
                c.dispatch_attempt_id, c.dispatch_requested_at, c.dispatch_requested_by, c.dispatch_failure_code, c.dispatch_failed_at,
                c.packed_at, c.withdrawn_at,
                c.pending_repack_packed_at, c.pending_repack_carrier_name, c.pending_repack_box_count, c.pending_repack_weight_grams,
                c.pending_repack_expected_delivery_at, c.pending_repack_by_membership_id, c.docket_number_key, c.invoice_number, c.eway_value_paise, c.eway_bill_number, c.eway_bill_date, c.eway_valid_until, c.vehicle_number, c.transporter_id, c.transporter_name, c.eway_recorded_at, c.eway_recorded_by, c.version, c.correction_reason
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
         AND    (c.created_at, c.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
         ORDER  BY c.created_at DESC, c.id DESC
         LIMIT  sqlc.arg('row_limit')) n
ORDER  BY n.created_at DESC, n.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListConsignmentNotesPageOfDocket :many
-- The note list searched by docket across the whole company: the prefix range of idx_dispatch_consignment_notes_tenant_docket
-- first (its LIMIT also keeps the planner from walking the company's keyset instead), then the other filters and the newest page.
-- The read is the docket's matches: CountConsignmentNotesOfDocket refuses a search over more of them than match_cap.
SELECT id, tenant_id, order_id, status, carrier_name, docket_number,
       box_count, weight_grams, expected_delivery_at,
       dispatched_at, in_transit_at, delivered_at, failed_at, failure_reason,
       created_at, created_by_membership_id, customer_lead_id,
       dispatch_attempt_id, dispatch_requested_at, dispatch_requested_by, dispatch_failure_code, dispatch_failed_at,
       packed_at, withdrawn_at,
       pending_repack_packed_at, pending_repack_carrier_name, pending_repack_box_count, pending_repack_weight_grams,
       pending_repack_expected_delivery_at, pending_repack_by_membership_id, docket_number_key, invoice_number, eway_value_paise, eway_bill_number, eway_bill_date, eway_valid_until, vehicle_number, transporter_id, transporter_name, eway_recorded_at, eway_recorded_by, version, correction_reason
FROM  (SELECT id, tenant_id, order_id, status, carrier_name, docket_number,
       box_count, weight_grams, expected_delivery_at,
       dispatched_at, in_transit_at, delivered_at, failed_at, failure_reason,
       created_at, created_by_membership_id, customer_lead_id,
       dispatch_attempt_id, dispatch_requested_at, dispatch_requested_by, dispatch_failure_code, dispatch_failed_at,
       packed_at, withdrawn_at,
       pending_repack_packed_at, pending_repack_carrier_name, pending_repack_box_count, pending_repack_weight_grams,
       pending_repack_expected_delivery_at, pending_repack_by_membership_id, docket_number_key, invoice_number, eway_value_paise, eway_bill_number, eway_bill_date, eway_valid_until, vehicle_number, transporter_id, transporter_name, eway_recorded_at, eway_recorded_by, version, correction_reason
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
AND    (c.created_at, c.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY c.created_at DESC, c.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListConsignmentNotesByIDs :many
-- The rows of the keys a walk answered, one probe of the primary key per id: written as id = ANY, the generic plan
-- walked the company's lead index instead.
SELECT n.id, n.tenant_id, n.order_id, n.status, n.carrier_name, n.docket_number,
       n.box_count, n.weight_grams, n.expected_delivery_at,
       n.dispatched_at, n.in_transit_at, n.delivered_at, n.failed_at, n.failure_reason,
       n.created_at, n.created_by_membership_id, n.customer_lead_id,
       n.dispatch_attempt_id, n.dispatch_requested_at, n.dispatch_requested_by, n.dispatch_failure_code, n.dispatch_failed_at,
       n.packed_at, n.withdrawn_at,
       n.pending_repack_packed_at, n.pending_repack_carrier_name, n.pending_repack_box_count, n.pending_repack_weight_grams,
       n.pending_repack_expected_delivery_at, n.pending_repack_by_membership_id, n.docket_number_key, n.invoice_number, n.eway_value_paise, n.eway_bill_number, n.eway_bill_date, n.eway_valid_until, n.vehicle_number, n.transporter_id, n.transporter_name, n.eway_recorded_at, n.eway_recorded_by, n.version, n.correction_reason
FROM   unnest(sqlc.arg('ids')::uuid[]) AS wanted(note_id)
CROSS  JOIN LATERAL (SELECT * FROM dispatch.consignment_notes c
                     WHERE  c.id = wanted.note_id AND c.tenant_id = sqlc.arg('tenant_id')
                     LIMIT  1) n;

-- name: GetConsignmentNoteByIDForUpdate :one
-- Row-locks the note for the UpdateFn transaction so concurrent status
-- transitions serialise.
SELECT id, tenant_id, order_id, status, carrier_name, docket_number,
       box_count, weight_grams, expected_delivery_at,
       dispatched_at, in_transit_at, delivered_at, failed_at, failure_reason,
       created_at, created_by_membership_id, customer_lead_id,
       dispatch_attempt_id, dispatch_requested_at, dispatch_requested_by, dispatch_failure_code, dispatch_failed_at,
       packed_at, withdrawn_at,
       pending_repack_packed_at, pending_repack_carrier_name, pending_repack_box_count, pending_repack_weight_grams,
       pending_repack_expected_delivery_at, pending_repack_by_membership_id, docket_number_key, invoice_number, eway_value_paise, eway_bill_number, eway_bill_date, eway_valid_until, vehicle_number, transporter_id, transporter_name, eway_recorded_at, eway_recorded_by, version, correction_reason
FROM   dispatch.consignment_notes
WHERE  id = $1
FOR UPDATE;

-- name: UpdateConsignmentNoteState :exec
-- Persists the mutable lifecycle columns, the dispatch saga's attempt included, and the pack the note serves: a newer
-- pack of the order (after it went back to quotation) refreshes carrier, box_count, weight and expected_delivery with
-- packed_at (apply credit plan 2 T8). The pending_repack_* columns are a newer pack recorded while the note was dispatching
-- (T8 re-review 2). created_* never change.
UPDATE dispatch.consignment_notes SET
    status         = $2,
    docket_number  = $3,
    dispatched_at  = $4,
    in_transit_at  = $5,
    delivered_at   = $6,
    failed_at      = $7,
    failure_reason = $8,
    dispatch_attempt_id   = $9,
    dispatch_requested_at = $10,
    dispatch_requested_by = $11,
    dispatch_failure_code = $12,
    dispatch_failed_at    = $13,
    carrier_name          = $14,
    box_count             = $15,
    weight_grams          = $16,
    expected_delivery_at  = $17,
    packed_at             = $18,
    withdrawn_at          = $19,
    pending_repack_packed_at            = $20,
    pending_repack_carrier_name         = $21,
    pending_repack_box_count            = $22,
    pending_repack_weight_grams         = $23,
    pending_repack_expected_delivery_at = $24,
    pending_repack_by_membership_id     = $25,
    eway_bill_number = $26,
    eway_bill_date = $27,
    eway_valid_until = $28,
    vehicle_number = $29,
    transporter_id = $30,
    transporter_name = $31,
    eway_recorded_at = $32,
    eway_recorded_by = $33,
    correction_reason = $34
WHERE id = $1;

-- name: CountConsignmentNotesOfDocket :one
-- How many notes of the company a docket search matches, counted no further than cap: the search is refused over it.
SELECT count(*)::bigint
FROM  (SELECT 1
       FROM   dispatch.consignment_notes
       WHERE  tenant_id = sqlc.arg('tenant_id')
       AND    docket_number_key >= lower(sqlc.arg('docket')::text)
       AND    docket_number_key < lower(sqlc.arg('docket')::text) || chr(1114111)
       LIMIT  sqlc.arg('cap')) m;

-- name: InsertOrderInvoice :exec
-- The order's invoice as Dispatch knows it: recorded once, so the first value wins.
INSERT INTO dispatch.order_invoices (tenant_id, order_id, invoice_number, eway_value_paise)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, order_id) DO NOTHING;

-- name: CopyOrderInvoiceToNote :exec
UPDATE dispatch.consignment_notes n
SET    invoice_number = i.invoice_number, eway_value_paise = i.eway_value_paise
FROM   dispatch.order_invoices i
WHERE  i.tenant_id = $1 AND i.order_id = $2
AND    n.tenant_id = i.tenant_id AND n.order_id = i.order_id AND n.invoice_number IS NULL;
