-- Orders module — customer credit applications (migration 20261217010001; apply-credit spec 2026-12-14): a customer's
-- credit set against what the customer owes, one row per application or reversal. Append-only: the application role may
-- only SELECT and INSERT (20261217010002); an application is undone by its reversal, a row naming it (reverses_id,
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
-- never a target) and its bill date (scalar sub-selects too: with the projection left-joined, a join became a bitmap
-- read of the company's openings under a generic plan). An invoice issued whose receivable has not opened yet (orders.invoice_issued.v1's
-- money step opens it a moment after the issue) answers receivable_opening, owing 0, with its issue instant and its
-- order's customer: the invoice and its order are probed by their keys, in scalar sub-selects the planner never turns
-- into a join (a join became a bitmap read of the company's invoices under a generic plan), and only when the
-- projection has no row for it. One row per ref named; a ref of no document has no customer (the caller drops it).
-- An invoice's order_settling says its order is cancelled and has no settlement yet (final money review I1, re-review
-- N2 and N3: frozen until the settlement runs, then the normal rules again): the order by its key, through the
-- projection's order_id or, still opening, the invoice's (two probes: one COALESCE of both ids became a bitmap read of
-- the company's orders under a generic plan), and the settlement by its key (tenant_id, order_id), only for a cancelled
-- order; false for an opening. The arrays are parallel: kinds[i] names the kind of ids[i].
SELECT u.kind::text AS document_kind, u.id::uuid AS document_id,
       COALESCE(v.customer_lead_id,
                (SELECT r.customer_lead_id FROM orders.orders r
                 WHERE  r.tenant_id = sqlc.arg('tenant_id')
                   AND  r.id = (SELECT i.order_id FROM orders.invoices i
                                WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = u.id AND u.kind = 'invoice'))) AS customer_lead_id,
       COALESCE(v.issued_at,
                (SELECT i.issued_at FROM orders.invoices i
                 WHERE  i.tenant_id = sqlc.arg('tenant_id') AND i.id = u.id AND u.kind = 'invoice')) AS issued_at,
       COALESCE(v.outstanding_paise, 0)::bigint AS outstanding_paise,
       (v.document_id IS NULL)::boolean AS receivable_opening,
       COALESCE((SELECT o.kind FROM orders.opening_receivables o
                 WHERE  o.tenant_id = v.tenant_id AND o.id = v.opening_receivable_id), '')::text AS opening_kind,
       (SELECT o.bill_date FROM orders.opening_receivables o
        WHERE  o.tenant_id = v.tenant_id AND o.id = v.opening_receivable_id) AS opening_bill_date,
       COALESCE((SELECT r.state = 'cancelled'
                        AND NOT EXISTS (SELECT 1 FROM orders.order_cancel_settlements s
                                        WHERE  s.tenant_id = r.tenant_id AND s.order_id = r.id)
                 FROM   orders.orders r
                 WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = v.order_id),
                (SELECT r.state = 'cancelled'
                        AND NOT EXISTS (SELECT 1 FROM orders.order_cancel_settlements s
                                        WHERE  s.tenant_id = r.tenant_id AND s.order_id = r.id)
                 FROM   orders.orders r
                 WHERE  r.tenant_id = sqlc.arg('tenant_id')
                   AND  r.id = (SELECT i.order_id FROM orders.invoices i
                                WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = u.id AND u.kind = 'invoice')),
                false)::boolean AS order_settling
FROM   (SELECT unnest(sqlc.arg('kinds')::text[]) AS kind,
               unnest(sqlc.arg('ids')::uuid[])   AS id) AS u
LEFT   JOIN orders.receivables v ON v.tenant_id = sqlc.arg('tenant_id') AND v.document_kind = u.kind AND v.document_id = u.id;

-- name: ListCreditApplicationsByParty :many
-- One customer's applications and reversals, newest first (GET /orders/credit-applications?party_id=, apply credit plan 2
-- Task 14): the page is cut in the sub-select, walking idx_orders_credit_apps_party from the keyset (created_at, id) and
-- stopping at row_limit, and only the page's rows are probed for their reversal through
-- uq_orders_credit_applications_reverses (a scalar sub-select: at most one row, never turned into a join). The
-- documents' numbers are read after the page is cut (ListCreditDocumentNumbers), never for the row read past it.
SELECT page.id, page.party_id, page.source_kind, page.source_id, page.target_kind, page.target_id, page.amount_paise, page.reverses_id,
       page.reason, page.applied_on, page.created_at, page.created_by_membership_id, page.operator_person_id,
       (SELECT r.id FROM orders.credit_applications r WHERE r.tenant_id = page.tenant_id AND r.reverses_id = page.id) AS reversed_by_id
FROM   (SELECT a.id, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise, a.reverses_id, a.reason,
               a.applied_on, a.created_at, a.created_by_membership_id, a.operator_person_id
        FROM   orders.credit_applications a
        WHERE  a.tenant_id = sqlc.arg('tenant_id')
        AND    a.party_id  = sqlc.arg('party_id')
        AND    (a.created_at, a.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
        ORDER  BY a.created_at DESC, a.id DESC
        LIMIT  sqlc.arg('row_limit')) page
ORDER  BY page.created_at DESC, page.id DESC;

-- name: ListCreditApplicationsBySource :many
-- One source's applications and reversals (a receipt's, an opening credit's, an overpaid invoice's), newest first: as
-- ListCreditApplicationsByParty, walking idx_orders_credit_apps_source.
SELECT page.id, page.party_id, page.source_kind, page.source_id, page.target_kind, page.target_id, page.amount_paise, page.reverses_id,
       page.reason, page.applied_on, page.created_at, page.created_by_membership_id, page.operator_person_id,
       (SELECT r.id FROM orders.credit_applications r WHERE r.tenant_id = page.tenant_id AND r.reverses_id = page.id) AS reversed_by_id
FROM   (SELECT a.id, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise, a.reverses_id, a.reason,
               a.applied_on, a.created_at, a.created_by_membership_id, a.operator_person_id
        FROM   orders.credit_applications a
        WHERE  a.tenant_id = sqlc.arg('tenant_id')
        AND    a.source_id = sqlc.arg('source_id')
        AND    (a.created_at, a.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
        ORDER  BY a.created_at DESC, a.id DESC
        LIMIT  sqlc.arg('row_limit')) page
ORDER  BY page.created_at DESC, page.id DESC;

-- name: ListCreditApplicationsByTarget :many
-- One target's applications and reversals (an invoice's, an opening bill's), newest first: as
-- ListCreditApplicationsByParty, walking idx_orders_credit_apps_target.
SELECT page.id, page.party_id, page.source_kind, page.source_id, page.target_kind, page.target_id, page.amount_paise, page.reverses_id,
       page.reason, page.applied_on, page.created_at, page.created_by_membership_id, page.operator_person_id,
       (SELECT r.id FROM orders.credit_applications r WHERE r.tenant_id = page.tenant_id AND r.reverses_id = page.id) AS reversed_by_id
FROM   (SELECT a.id, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise, a.reverses_id, a.reason,
               a.applied_on, a.created_at, a.created_by_membership_id, a.operator_person_id
        FROM   orders.credit_applications a
        WHERE  a.tenant_id = sqlc.arg('tenant_id')
        AND    a.target_id = sqlc.arg('target_id')
        AND    (a.created_at, a.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
        ORDER  BY a.created_at DESC, a.id DESC
        LIMIT  sqlc.arg('row_limit')) page
ORDER  BY page.created_at DESC, page.id DESC;

-- name: ListCreditDocumentNumbers :many
-- The numbers of the documents a page of applications names, as people know them: a receipt's sequence (the caller
-- formats RCT-0001), an invoice's number, an opening's own (maybe empty). An opening's number is read where the
-- receivables read model carries it (invoice_number, kept by SetOpeningReceivableNumber), the one place ListCustomerCredits
-- reads it too. One key probe per document named, by its kind, in scalar sub-selects the planner never turns into a
-- join. A document not there answers 0 and no number. The arrays are parallel: kinds[i] names the kind of ids[i].
SELECT u.kind::text AS document_kind, u.id::uuid AS document_id,
       COALESCE(CASE u.kind
           WHEN 'receipt' THEN (SELECT r.number_seq FROM orders.receipts r WHERE r.tenant_id = sqlc.arg('tenant_id') AND r.id = u.id)
       END, 0)::bigint AS receipt_seq,
       COALESCE(CASE u.kind
           WHEN 'invoice' THEN (SELECT i.number_display FROM orders.invoices i WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.id = u.id)
           WHEN 'opening' THEN (SELECT v.invoice_number FROM orders.receivables v
                                WHERE v.tenant_id = sqlc.arg('tenant_id') AND v.document_kind = 'opening' AND v.document_id = u.id)
       END, '')::text AS number
FROM   (SELECT unnest(sqlc.arg('kinds')::text[]) AS kind,
               unnest(sqlc.arg('ids')::uuid[])   AS id) AS u;

-- name: ListCustomerCredits :many
-- What stands to one customer's credit, one row per credit still to apply (GET /orders/customers/{id}/credits): its
-- receipts' money on account (not cancelled, not pending or held for an order) and its receivables below zero (an
-- opening credit, an overpaid invoice). The same two sets orders.customer_credit_to_apply_paise sums, each arm spelling
-- its partial index's predicate (idx_orders_receipts_customer_on_account, idx_orders_receivables_tenant_credits): the
-- live credits only, never the customer's history. A receipt is dated received_on, an opening its bill date (its key
-- probed), an invoice by the business day of issued_at, which the caller reads (doc_on NULL; issued_at only for an
-- invoice). In no order: the caller sorts the live set.
SELECT 'receipt'::text AS source_kind, r.id AS source_id, r.number_seq, ''::text AS number, r.received_on AS doc_on,
       NULL::timestamptz AS issued_at, r.on_account_paise AS available_paise
FROM   orders.receipts r
WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = sqlc.arg('customer_lead_id')
AND    r.on_account_paise > 0 AND r.cancelled_at IS NULL AND r.earmark NOT IN ('pending', 'held')
UNION ALL
SELECT v.document_kind::text, v.document_id, 0::bigint, v.invoice_number,
       (SELECT o.bill_date FROM orders.opening_receivables o WHERE o.tenant_id = v.tenant_id AND o.id = v.opening_receivable_id),
       CASE WHEN v.document_kind = 'invoice' THEN v.issued_at END, -v.outstanding_paise
FROM   orders.receivables v
WHERE  v.tenant_id = sqlc.arg('tenant_id') AND v.customer_lead_id = sqlc.arg('customer_lead_id') AND v.outstanding_paise < 0;
