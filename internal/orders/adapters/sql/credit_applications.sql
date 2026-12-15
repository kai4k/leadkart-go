-- Orders module — customer credit applications (migration 20261215010001; apply-credit spec 2026-12-14): a customer's
-- credit set against what the customer owes, one row per application or reversal. Append-only: the application role may
-- only SELECT and INSERT (20261215010002); an application is undone by its reversal, a row naming it (reverses_id,
-- unique per company). The rows are customer money: written only under the customer's money lock, which the adapter
-- checks, and the receivables of every document they name are recomputed in the same transaction (receivables.sql).
-- RLS scopes every read to the company; the reads key on tenant_id too.

-- name: InsertCreditApplications :exec
-- One write's entries in ONE statement (a multi-row INSERT ... SELECT FROM unnest). The arrays are parallel, one element
-- per entry; a NULL element of reverses_ids is an application, and exactly one of created_bys and operator_person_ids is
-- set per entry (the author CHECK).
INSERT INTO orders.credit_applications (
    id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, reverses_id, reason,
    applied_on, created_at, created_by_membership_id, operator_person_id
)
SELECT u.id, sqlc.arg('tenant_id')::uuid, u.party_id, u.source_kind, u.source_id, u.target_kind, u.target_id, u.amount_paise,
       u.reverses_id, u.reason, u.applied_on, u.created_at, u.created_by, u.operator_person_id
FROM   (SELECT unnest(sqlc.arg('ids')::uuid[])                  AS id,
               unnest(sqlc.arg('party_ids')::uuid[])            AS party_id,
               unnest(sqlc.arg('source_kinds')::text[])         AS source_kind,
               unnest(sqlc.arg('source_ids')::uuid[])           AS source_id,
               unnest(sqlc.arg('target_kinds')::text[])         AS target_kind,
               unnest(sqlc.arg('target_ids')::uuid[])           AS target_id,
               unnest(sqlc.arg('amounts_paise')::bigint[])      AS amount_paise,
               unnest(sqlc.arg('reverses_ids')::uuid[])         AS reverses_id,
               unnest(sqlc.arg('reasons')::text[])              AS reason,
               unnest(sqlc.arg('applied_ons')::date[])          AS applied_on,
               unnest(sqlc.arg('created_ats')::timestamptz[])   AS created_at,
               unnest(sqlc.arg('created_bys')::uuid[])          AS created_by,
               unnest(sqlc.arg('operator_person_ids')::uuid[])  AS operator_person_id) AS u;

-- name: GetCreditApplication :one
-- One entry by its key, with the id of the entry reversing it (NULL while it stands), found through
-- uq_orders_credit_applications_reverses.
SELECT sqlc.embed(a), r.id AS reversed_by_id
FROM   orders.credit_applications a
LEFT   JOIN orders.credit_applications r ON r.tenant_id = a.tenant_id AND r.reverses_id = a.id
WHERE  a.tenant_id = sqlc.arg('tenant_id')
AND    a.id        = sqlc.arg('id');

-- name: ListLiveCreditApplicationsBySource :many
-- A source's applications that stand: neither a reversal nor reversed, oldest first. The source's entries come through
-- idx_orders_credit_apps_source, walked backward (its order is created_at DESC, id DESC), so they arrive in order with
-- no sort; each is probed for its reversal through uq_orders_credit_applications_reverses. The probe is a scalar
-- sub-select (at most one row: reverses_id is unique), which the planner never turns into a join: a NOT EXISTS became,
-- under a generic plan, a merge anti-join walking the company's every reversal.
SELECT a.id, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise, a.reverses_id,
       a.reason, a.applied_on, a.created_at, a.created_by_membership_id, a.operator_person_id
FROM   orders.credit_applications a
WHERE  a.tenant_id   = sqlc.arg('tenant_id')
AND    a.source_id   = sqlc.arg('source_id')
AND    a.reverses_id IS NULL
AND    (SELECT r.id FROM orders.credit_applications r WHERE r.tenant_id = a.tenant_id AND r.reverses_id = a.id) IS NULL
ORDER  BY a.created_at, a.id;

-- name: ListOrdersOfInvoices :many
-- The orders of the invoices an application write names (each invoice's receivable is recomputed by its order), one
-- key probe per invoice: a scalar sub-select per id, which the planner never turns into a join (a join became a bitmap
-- read of the ids as one set under a generic plan). An id of no invoice answers NULL.
SELECT (SELECT i.order_id FROM orders.invoices i WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = u.id) AS order_id
FROM   (SELECT unnest(sqlc.arg('invoice_ids')::uuid[]) AS id) AS u;

-- name: ListCreditBalances :many
-- What each named document owes, for the line check of an application write (creditapplication.BalanceReader), read
-- under the customer's money lock: its receivable by the projection's key (tenant_id, document_kind, document_id), one
-- probe per document named, and an opening's own row by its key, for its kind (an on-account opening is a credit,
-- never a target) and its bill date. The arrays are parallel: kinds[i] names the kind of ids[i].
SELECT v.document_kind, v.document_id, v.customer_lead_id, v.issued_at, v.outstanding_paise,
       COALESCE(o.kind, '')::text AS opening_kind, o.bill_date AS opening_bill_date
FROM   (SELECT unnest(sqlc.arg('kinds')::text[]) AS kind,
               unnest(sqlc.arg('ids')::uuid[])   AS id) AS u
JOIN   orders.receivables v ON v.tenant_id = sqlc.arg('tenant_id') AND v.document_kind = u.kind AND v.document_id = u.id
LEFT   JOIN orders.opening_receivables o ON o.tenant_id = v.tenant_id AND o.id = v.opening_receivable_id;
