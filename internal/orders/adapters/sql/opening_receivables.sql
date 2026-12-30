-- Orders module — opening receivables (migration 20261210040001): what customers owed at the cut-over,
-- posted once by an import, never changed. Tenant scoping is enforced by RLS; every WHERE keys on
-- tenant_id anyway.

-- name: InsertOpeningReceivables :exec
-- One chunk's entries in ONE statement (ADR 0080: a multi-row INSERT ... SELECT FROM unnest, never
-- COPY). The arrays are parallel, one element per entry; has_bill_amount says whether bill_amounts
-- holds the bill's amount (sqlc types an int8[] as []int64, which has no NULL); a NULL element of
-- created_bys or operator_person_ids is the author that is not set (ADR 0080: exactly one is).
INSERT INTO orders.opening_receivables (
    id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days,
    bill_amount_paise, open_paise, import_id, created_at, created_by_membership_id, operator_person_id, source_key
)
SELECT u.id, sqlc.arg('tenant_id')::uuid, u.customer_lead_id, u.kind, u.number, u.bill_date, u.due_on, u.terms_days,
       CASE WHEN u.has_bill_amount THEN u.bill_amount END, u.open_paise, u.import_id, u.created_at, u.created_by,
       u.operator_person_id, NULLIF(u.source_key, '')
FROM   (SELECT unnest(sqlc.arg('ids')::uuid[])                AS id,
               unnest(sqlc.arg('customer_lead_ids')::uuid[])  AS customer_lead_id,
               unnest(sqlc.arg('kinds')::text[])              AS kind,
               unnest(sqlc.arg('numbers')::text[])            AS number,
               unnest(sqlc.arg('bill_dates')::date[])         AS bill_date,
               unnest(sqlc.arg('due_ons')::date[])            AS due_on,
               unnest(sqlc.arg('terms_days')::integer[])      AS terms_days,
               unnest(sqlc.arg('has_bill_amount')::boolean[]) AS has_bill_amount,
               unnest(sqlc.arg('bill_amounts')::bigint[])     AS bill_amount,
               unnest(sqlc.arg('open_paise')::bigint[])       AS open_paise,
               unnest(sqlc.arg('import_ids')::uuid[])         AS import_id,
               unnest(sqlc.arg('created_ats')::timestamptz[]) AS created_at,
               unnest(sqlc.arg('created_bys')::uuid[])        AS created_by,
               unnest(sqlc.arg('operator_person_ids')::uuid[]) AS operator_person_id,
               unnest(sqlc.arg('source_keys')::text[])        AS source_key) AS u;

-- name: GetOpeningReceivable :one
SELECT id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days, bill_amount_paise,
       open_paise, import_id, created_at, created_by_membership_id, operator_person_id, source_key,
       cancelled_at, cancel_reason, cancelled_by_membership_id, cancel_operator_person_id
FROM   orders.opening_receivables
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: GetOpeningReceivableForUpdate :one
-- The entry a fill of its number reads and rewrites (lane OA round 1), locked FOR NO KEY UPDATE: the number
-- is no key, so a payment's foreign-key share lock on the entry never waits for it.
SELECT id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days, bill_amount_paise,
       open_paise, import_id, created_at, created_by_membership_id, operator_person_id, source_key,
       cancelled_at, cancel_reason, cancelled_by_membership_id, cancel_operator_person_id
FROM   orders.opening_receivables
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
FOR    NO KEY UPDATE;

-- name: FillOpeningReceivableNumber :execrows
-- Fills the number of a bill imported without one (lane OA round 1, owner 2026-12-14): only a bill, only
-- an empty number (the domain's FillNumber decides; trg_orders_opening_receivables_fill_only holds the
-- database to it). A number another bill of the customer holds on that date is a unique violation of
-- uq_orders_opening_receivables_bill.
UPDATE orders.opening_receivables
SET    number    = sqlc.arg('number')
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
AND    kind      = 'bill'
AND    number    = '';

-- name: SetOpeningReceivableNumber :execrows
-- The filled number of a bill on its receivable row, and nothing else: the fill is no money write (no money lock), so it
-- never recomputes what the row owes (what applications moved stays as stored). Under the opening row's lock.
UPDATE orders.receivables
SET    invoice_number = sqlc.arg('number'), updated_at = now()
WHERE  tenant_id     = sqlc.arg('tenant_id')
AND    document_kind = 'opening'
AND    document_id   = sqlc.arg('id');

-- name: CancelOpeningReceivable :execrows
-- Cancels a standing entry (the domain's Cancel decides, under the customer's money lock).
UPDATE orders.opening_receivables
SET    cancelled_at               = sqlc.arg('cancelled_at'),
       cancel_reason              = sqlc.arg('cancel_reason'),
       cancelled_by_membership_id = sqlc.arg('cancelled_by_membership_id'),
       cancel_operator_person_id  = sqlc.arg('cancel_operator_person_id')
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
AND    cancelled_at IS NULL;

-- name: ZeroOpeningReceivableRow :execrows
-- A cancelled entry's receivable row owes nothing and counts for nothing. No money has moved on it, so the row still
-- adds up.
UPDATE orders.receivables
SET    billed_paise = 0, outstanding_paise = 0, updated_at = now()
WHERE  tenant_id     = sqlc.arg('tenant_id')
AND    document_kind = 'opening'
AND    document_id   = sqlc.arg('id');

-- name: InsertOpeningReceivableRows :exec
-- The receivable row of each opening a chunk just posted (in the chunk's transaction): new rows only, never a
-- recompute of a stored one, so no money lock is needed (nothing else can name a row not yet committed); a stored
-- row is a unique violation. outstanding = open; an opening takes no payment, credit note, write-off, bounce charge or
-- cheque, so those are 0 and the row adds up. The bill date is the row's issue instant: midnight UTC of it.
INSERT INTO orders.receivables (
    tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, due_on,
    billed_paise, received_paise, credited_paise, written_off_paise, charges_paise, in_cheques_paise,
    outstanding_paise, updated_at, created_by_membership_id, operator_person_id
)
SELECT r.tenant_id, r.id, r.customer_lead_id, r.number, (r.bill_date::timestamp AT TIME ZONE 'UTC'), r.due_on,
       r.open_paise, 0, 0, 0, 0, 0,
       r.open_paise, now(), r.created_by_membership_id, r.operator_person_id
FROM   orders.opening_receivables r
WHERE  r.tenant_id = sqlc.arg('tenant_id')
AND    r.id = ANY(sqlc.arg('ids')::uuid[]);

-- name: OpeningReceivableBalance :one
-- The opening's receivable as the projection keeps it (a probe of its primary key, (tenant, kind, document)): the stored
-- outstanding (net of the applications, plan 2 Task 11), the customer credit applied to it (applied_in_paise: the
-- applications naming it as their target, net of reversals) and its own credit applied to other bills
-- (applied_out_paise: an opening credit as a source). An opening takes no payments: its received_paise is 0, not read.
SELECT r.outstanding_paise, r.applied_in_paise, r.applied_out_paise
FROM   orders.receivables r
WHERE  r.tenant_id     = sqlc.arg('tenant_id')
AND    r.document_kind = 'opening'
AND    r.document_id   = sqlc.arg('opening_receivable_id');


-- name: ListOpeningReceivableIDsByKeys :many
-- The company's openings holding one of the natural keys (final review I1): a bill or a numbered on-account
-- receipt by its customer, kind, number and date, a difference by its customer alone (the arrays are
-- parallel; a difference's number and date elements are ignored). A bill or an on-account receipt without a
-- number has no natural key and is never answered. Served by uq_orders_opening_receivables_bill, _difference and
-- _on_account.
SELECT o.id, o.customer_lead_id, o.kind, o.number, o.bill_date
FROM   (SELECT unnest(sqlc.arg('customer_lead_ids')::uuid[]) AS customer_lead_id,
               unnest(sqlc.arg('kinds')::text[])             AS kind,
               unnest(sqlc.arg('numbers')::text[])           AS number,
               unnest(sqlc.arg('bill_dates')::date[])        AS bill_date) AS k
JOIN   orders.opening_receivables o
  ON   o.tenant_id        = sqlc.arg('tenant_id')::uuid
 AND   o.customer_lead_id = k.customer_lead_id
 AND   o.kind             = k.kind
 AND   (k.kind = 'difference' OR (o.number = k.number AND o.bill_date = k.bill_date))
 AND   (k.kind = 'difference' OR k.number <> '')
 AND   o.cancelled_at IS NULL;

-- name: ListOpeningReceivablesBySourceKeys :many
-- The entries an import landed under one of the keys: each key's entry and the import that landed it.
-- Served by uq_orders_opening_receivables_source_key.
SELECT id, source_key::text AS source_key, import_id
FROM   orders.opening_receivables
WHERE  tenant_id  = sqlc.arg('tenant_id')::uuid
AND    source_key = ANY(sqlc.arg('source_keys')::text[])
AND    cancelled_at IS NULL;
