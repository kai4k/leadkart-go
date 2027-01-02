-- Purchase module — opening payables (migration 20261210040002): what the company owed its suppliers at
-- the cut-over, from its old books. The row is its own payables projection, like a bill: the imported
-- values are written once, the settlement (paid, applied, outstanding) moves under the supplier's money lock
-- (supplier_money.sql) and the row's lock. RLS scopes
-- every read to the company; the writes key on tenant_id too.

-- name: InsertOpeningPayables :exec
-- One chunk's entries in ONE statement (ADR 0080: a multi-row INSERT ... SELECT FROM unnest, never COPY).
-- The arrays are parallel, one element per entry; has_bill_amount says whether bill_amounts holds the
-- bill's amount (sqlc types an int8[] as []int64, which has no NULL); a NULL element of created_bys or
-- operator_person_ids is the author that is not set (ADR 0080: exactly one is). Nothing is paid yet.
INSERT INTO purchase.opening_payables (
    id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days, bill_amount_paise, open_paise,
    paid_paise, outstanding_paise, import_id, source_key, version, created_at, updated_at, created_by_membership_id, operator_person_id
)
SELECT u.id, sqlc.arg('tenant_id')::uuid, u.supplier_id, u.kind, u.number, u.bill_date, u.due_on, u.terms_days,
       CASE WHEN u.has_bill_amount THEN u.bill_amount END, u.open_paise, 0, u.open_paise, u.import_id, NULLIF(u.source_key, ''), 0,
       u.created_at, u.created_at, u.created_by, u.operator_person_id
FROM   (SELECT unnest(sqlc.arg('ids')::uuid[])                AS id,
               unnest(sqlc.arg('supplier_ids')::uuid[])       AS supplier_id,
               unnest(sqlc.arg('kinds')::text[])              AS kind,
               unnest(sqlc.arg('numbers')::text[])            AS number,
               unnest(sqlc.arg('bill_dates')::date[])         AS bill_date,
               unnest(sqlc.arg('due_ons')::date[])            AS due_on,
               unnest(sqlc.arg('terms_days')::integer[])      AS terms_days,
               unnest(sqlc.arg('has_bill_amount')::boolean[]) AS has_bill_amount,
               unnest(sqlc.arg('bill_amounts')::bigint[])     AS bill_amount,
               unnest(sqlc.arg('open_paise')::bigint[])       AS open_paise,
               unnest(sqlc.arg('import_ids')::uuid[])         AS import_id,
               unnest(sqlc.arg('source_keys')::text[])          AS source_key,
               unnest(sqlc.arg('created_ats')::timestamptz[]) AS created_at,
               unnest(sqlc.arg('created_bys')::uuid[])        AS created_by,
               unnest(sqlc.arg('operator_person_ids')::uuid[]) AS operator_person_id) AS u;

-- name: GetOpeningPayable :one
SELECT id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days, bill_amount_paise, open_paise,
       paid_paise, outstanding_paise, import_id, version, created_at, updated_at, created_by_membership_id, operator_person_id, source_key, applied_paise,
       cancelled_at, cancel_reason, cancelled_by_membership_id, cancel_operator_person_id
FROM   purchase.opening_payables
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: GetOpeningPayableForUpdate :one
-- The row a credit application settles or a number fill writes, locked so a money write and a fill never lose each
-- other's change (two money writes of its supplier already queue on the supplier's money lock).
SELECT id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days, bill_amount_paise, open_paise,
       paid_paise, outstanding_paise, import_id, version, created_at, updated_at, created_by_membership_id, operator_person_id, source_key, applied_paise,
       cancelled_at, cancel_reason, cancelled_by_membership_id, cancel_operator_person_id
FROM   purchase.opening_payables
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
FOR    UPDATE;

-- name: UpdateOpeningPayable :exec
-- Only the settlement moves (paid, applied from an opening credit, outstanding), and a bill's missing number is
-- filled once (lane OA round 1); a cancel sets the cancel columns once (the trigger of migrations 20261214210002 and 20261215000001 refuses any other change).
UPDATE purchase.opening_payables
SET    paid_paise = sqlc.arg('paid_paise'), applied_paise = sqlc.arg('applied_paise'), outstanding_paise = sqlc.arg('outstanding_paise'),
       number = sqlc.arg('number'), version = sqlc.arg('version'), updated_at = sqlc.arg('updated_at'),
       cancelled_at = sqlc.narg('cancelled_at'), cancel_reason = sqlc.narg('cancel_reason'),
       cancelled_by_membership_id = sqlc.narg('cancelled_by_membership_id'), cancel_operator_person_id = sqlc.narg('cancel_operator_person_id')
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: ListOpeningBillKeys :many
-- The suppliers' live, numbered opening bills: the invoices the books took over at the cut-over. Served by
-- uq_purchase_opening_payables_bill.
SELECT supplier_id, number, bill_date
FROM   purchase.opening_payables
WHERE  tenant_id   = sqlc.arg('tenant_id')::uuid
AND    supplier_id = ANY(sqlc.arg('supplier_ids')::uuid[])
AND    kind        = 'bill'
AND    number     <> ''
AND    cancelled_at IS NULL;

-- name: ListOpeningPayableIDsByKeys :many
-- The company's openings holding one of the natural keys (final review I1): a numbered bill or on-account
-- payment by its supplier, kind, number and date, a difference by its supplier alone (the arrays are
-- parallel; a difference's number and date elements are ignored). A bill or an on-account payment without a
-- number has no natural key and is never answered. Served by uq_purchase_opening_payables_bill, _difference and
-- _on_account.
SELECT o.id, o.supplier_id, o.kind, o.number, o.bill_date
FROM   (SELECT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id,
               unnest(sqlc.arg('kinds')::text[])        AS kind,
               unnest(sqlc.arg('numbers')::text[])      AS number,
               unnest(sqlc.arg('bill_dates')::date[])   AS bill_date) AS k
JOIN   purchase.opening_payables o
  ON   o.tenant_id   = sqlc.arg('tenant_id')::uuid
 AND   o.supplier_id = k.supplier_id
 AND   o.kind        = k.kind
 AND   (k.kind = 'difference' OR (o.number = k.number AND o.bill_date = k.bill_date))
 AND   (k.kind = 'difference' OR k.number <> '')
 AND   o.cancelled_at IS NULL;

-- name: ListOpeningPayableIDsBySourceKeys :many
-- The company's openings carrying one of the source keys (the record is its own claim: design 2026-12-12
-- §4.2.1). Served by uq_purchase_opening_payables_source_key.
SELECT id, source_key, import_id
FROM   purchase.opening_payables
WHERE  tenant_id  = sqlc.arg('tenant_id')
AND    source_key = ANY(sqlc.arg('source_keys')::text[])
AND    cancelled_at IS NULL;
