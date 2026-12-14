-- Purchase module — credit applications (migration 20261215000001; apply-credit spec 2026-12-14): a supplier's
-- credit set against what is owed, one row per application or reversal. Append-only: the application role may
-- only SELECT and INSERT (20261215000002); an application is undone by its reversal, a row naming it
-- (reverses_id, unique per company). RLS scopes every read to the company; the reads key on tenant_id too.

-- name: InsertCreditApplications :exec
-- One write's entries in ONE statement (a multi-row INSERT ... SELECT FROM unnest, as the opening payables). The
-- arrays are parallel, one element per entry; a NULL element of reverses_ids is an application, and exactly one of
-- created_bys and operator_person_ids is set per entry (the author CHECK).
INSERT INTO purchase.credit_applications (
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
-- uq_purchase_credit_applications_reverses.
SELECT sqlc.embed(a), r.id AS reversed_by_id
FROM   purchase.credit_applications a
LEFT   JOIN purchase.credit_applications r ON r.tenant_id = a.tenant_id AND r.reverses_id = a.id
WHERE  a.tenant_id = sqlc.arg('tenant_id')
AND    a.id        = sqlc.arg('id');

-- name: ListLiveCreditApplicationsBySource :many
-- A source's applications that stand: neither a reversal nor reversed, in id order (UUIDv7: the order they were
-- written). The source's entries come through idx_purchase_credit_apps_source; each is probed for its reversal
-- through uq_purchase_credit_applications_reverses.
SELECT a.id, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise, a.reverses_id,
       a.reason, a.applied_on, a.created_at, a.created_by_membership_id, a.operator_person_id
FROM   purchase.credit_applications a
WHERE  a.tenant_id   = sqlc.arg('tenant_id')
AND    a.source_id   = sqlc.arg('source_id')
AND    a.reverses_id IS NULL
AND    NOT EXISTS (SELECT 1 FROM purchase.credit_applications r WHERE r.tenant_id = a.tenant_id AND r.reverses_id = a.id)
ORDER  BY a.id;

-- The credit-application lists (GET /purchase/credit-applications): a supplier's entries, a source's or a target's,
-- newest first, keyset on (created_at, id) DESC. Three statements, one plan each, each walking its own index
-- (idx_purchase_credit_apps_party / _source / _target) and stopping at the page (LIMIT inside the page subquery).
-- Only then does each row of the page read what it shows, each by a key: the entry reversing it
-- (uq_purchase_credit_applications_reverses), and the number of its source and of its target from that document's
-- primary key, the one kind the row names (a CASE evaluates only its branch's sub-select): a payment's or a debit
-- note's series number (source_seq), an opening payable's own number (source_ref), a bill's invoice number or an
-- opening payable's number (target_ref). A page reads at most a page of each document table, never a company's.

-- name: ListCreditApplicationsByParty :many
SELECT page.id, page.party_id, page.source_kind, page.source_id, page.target_kind, page.target_id, page.amount_paise, page.reverses_id,
       page.reason, page.applied_on, page.created_at, page.created_by_membership_id, page.operator_person_id,
       (SELECT r.id FROM purchase.credit_applications r WHERE r.tenant_id = page.tenant_id AND r.reverses_id = page.id) AS reversed_by_id,
       coalesce(CASE page.source_kind
           WHEN 'payment'    THEN (SELECT p.number_seq FROM purchase.supplier_payments p WHERE p.id = page.source_id AND p.tenant_id = page.tenant_id)
           WHEN 'debit_note' THEN (SELECT d.number_seq FROM purchase.debit_notes d WHERE d.id = page.source_id AND d.tenant_id = page.tenant_id)
       END, 0)::bigint AS source_seq,
       coalesce(CASE page.source_kind
           WHEN 'opening' THEN (SELECT o.number FROM purchase.opening_payables o WHERE o.id = page.source_id AND o.tenant_id = page.tenant_id)
       END, '')::text AS source_ref,
       coalesce(CASE page.target_kind
           WHEN 'bill'    THEN (SELECT b.invoice_no FROM purchase.bills b WHERE b.id = page.target_id AND b.tenant_id = page.tenant_id)
           WHEN 'opening' THEN (SELECT o.number FROM purchase.opening_payables o WHERE o.id = page.target_id AND o.tenant_id = page.tenant_id)
       END, '')::text AS target_ref
FROM   (SELECT a.id, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise, a.reverses_id, a.reason,
               a.applied_on, a.created_at, a.created_by_membership_id, a.operator_person_id
        FROM   purchase.credit_applications a
        WHERE  a.tenant_id = sqlc.arg('tenant_id')
        AND    a.party_id  = sqlc.arg('party_id')
        AND    (a.created_at, a.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
        ORDER  BY a.created_at DESC, a.id DESC
        LIMIT  sqlc.arg('row_limit')) page
ORDER  BY page.created_at DESC, page.id DESC;

-- name: ListCreditApplicationsBySource :many
SELECT page.id, page.party_id, page.source_kind, page.source_id, page.target_kind, page.target_id, page.amount_paise, page.reverses_id,
       page.reason, page.applied_on, page.created_at, page.created_by_membership_id, page.operator_person_id,
       (SELECT r.id FROM purchase.credit_applications r WHERE r.tenant_id = page.tenant_id AND r.reverses_id = page.id) AS reversed_by_id,
       coalesce(CASE page.source_kind
           WHEN 'payment'    THEN (SELECT p.number_seq FROM purchase.supplier_payments p WHERE p.id = page.source_id AND p.tenant_id = page.tenant_id)
           WHEN 'debit_note' THEN (SELECT d.number_seq FROM purchase.debit_notes d WHERE d.id = page.source_id AND d.tenant_id = page.tenant_id)
       END, 0)::bigint AS source_seq,
       coalesce(CASE page.source_kind
           WHEN 'opening' THEN (SELECT o.number FROM purchase.opening_payables o WHERE o.id = page.source_id AND o.tenant_id = page.tenant_id)
       END, '')::text AS source_ref,
       coalesce(CASE page.target_kind
           WHEN 'bill'    THEN (SELECT b.invoice_no FROM purchase.bills b WHERE b.id = page.target_id AND b.tenant_id = page.tenant_id)
           WHEN 'opening' THEN (SELECT o.number FROM purchase.opening_payables o WHERE o.id = page.target_id AND o.tenant_id = page.tenant_id)
       END, '')::text AS target_ref
FROM   (SELECT a.id, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise, a.reverses_id, a.reason,
               a.applied_on, a.created_at, a.created_by_membership_id, a.operator_person_id
        FROM   purchase.credit_applications a
        WHERE  a.tenant_id = sqlc.arg('tenant_id')
        AND    a.source_id = sqlc.arg('source_id')
        AND    (a.created_at, a.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
        ORDER  BY a.created_at DESC, a.id DESC
        LIMIT  sqlc.arg('row_limit')) page
ORDER  BY page.created_at DESC, page.id DESC;

-- name: ListCreditApplicationsByTarget :many
SELECT page.id, page.party_id, page.source_kind, page.source_id, page.target_kind, page.target_id, page.amount_paise, page.reverses_id,
       page.reason, page.applied_on, page.created_at, page.created_by_membership_id, page.operator_person_id,
       (SELECT r.id FROM purchase.credit_applications r WHERE r.tenant_id = page.tenant_id AND r.reverses_id = page.id) AS reversed_by_id,
       coalesce(CASE page.source_kind
           WHEN 'payment'    THEN (SELECT p.number_seq FROM purchase.supplier_payments p WHERE p.id = page.source_id AND p.tenant_id = page.tenant_id)
           WHEN 'debit_note' THEN (SELECT d.number_seq FROM purchase.debit_notes d WHERE d.id = page.source_id AND d.tenant_id = page.tenant_id)
       END, 0)::bigint AS source_seq,
       coalesce(CASE page.source_kind
           WHEN 'opening' THEN (SELECT o.number FROM purchase.opening_payables o WHERE o.id = page.source_id AND o.tenant_id = page.tenant_id)
       END, '')::text AS source_ref,
       coalesce(CASE page.target_kind
           WHEN 'bill'    THEN (SELECT b.invoice_no FROM purchase.bills b WHERE b.id = page.target_id AND b.tenant_id = page.tenant_id)
           WHEN 'opening' THEN (SELECT o.number FROM purchase.opening_payables o WHERE o.id = page.target_id AND o.tenant_id = page.tenant_id)
       END, '')::text AS target_ref
FROM   (SELECT a.id, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise, a.reverses_id, a.reason,
               a.applied_on, a.created_at, a.created_by_membership_id, a.operator_person_id
        FROM   purchase.credit_applications a
        WHERE  a.tenant_id = sqlc.arg('tenant_id')
        AND    a.target_id = sqlc.arg('target_id')
        AND    (a.created_at, a.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
        ORDER  BY a.created_at DESC, a.id DESC
        LIMIT  sqlc.arg('row_limit')) page
ORDER  BY page.created_at DESC, page.id DESC;
