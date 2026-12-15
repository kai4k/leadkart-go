-- Orders module — customer accounts and the credit gate (migration 20261130040003).
-- Tenant scoping is enforced by RLS; every WHERE keys on tenant_id anyway.

-- name: LockCustomerAccount :exec
-- The customer's money lock (P, owner 2026-12-15): ONE customer's money is one aggregate, and every write that changes
-- what the customer owes (a payment, credit note, write-off, cheque, receivable), an account change and a confirm that
-- reads the exposure take it. A transaction-scoped advisory lock on (tenant, lead): there may be no account row yet (no
-- row = all defaults), so there is no row to lock. Lock order: at most one order (or approval, or slip) row, then this;
-- several customers in ascending lead id; then the money rows. Nothing holding it waits for an order row.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg('tenant_id')::text || ':' || sqlc.arg('customer_lead_id')::text, 0));

-- name: MoneyLockHeld :one
-- Whether THIS transaction holds the customer's money lock (LockCustomerAccount's key): a granted advisory lock of this
-- backend whose 64-bit key (classid high, objid low, objsubid 1) is the same hash. The receivable refreshes ask it for
-- every customer they wrote, so a money write that forgot the lock fails instead of racing.
SELECT EXISTS (
    SELECT 1
    FROM   pg_catalog.pg_locks l
    WHERE  l.locktype = 'advisory'
    AND    l.pid      = pg_backend_pid()
    AND    l.database = (SELECT d.oid FROM pg_catalog.pg_database d WHERE d.datname = current_database())
    AND    l.granted
    AND    l.objsubid = 1
    AND    ((l.classid::bigint << 32) | l.objid::bigint)
           = hashtextextended(sqlc.arg('tenant_id')::text || ':' || sqlc.arg('customer_lead_id')::text, 0)
)::boolean AS held;

-- name: GetCustomerAccount :one
SELECT tenant_id, customer_lead_id, terms_days, limit_paise, hold, hold_reason, version,
       updated_by_membership_id, updated_at
FROM   orders.customer_accounts
WHERE  tenant_id        = sqlc.arg('tenant_id')
AND    customer_lead_id = sqlc.arg('customer_lead_id');

-- name: UpsertCustomerAccount :exec
INSERT INTO orders.customer_accounts (
    tenant_id, customer_lead_id, terms_days, limit_paise, hold, hold_reason, version,
    created_by_membership_id, updated_by_membership_id, updated_at
) VALUES (
    sqlc.arg('tenant_id'), sqlc.arg('customer_lead_id'), sqlc.narg('terms_days'), sqlc.narg('limit_paise'),
    sqlc.arg('hold'), sqlc.arg('hold_reason'), sqlc.arg('version'), sqlc.arg('updated_by'), sqlc.arg('updated_by'), sqlc.arg('updated_at')
)
ON CONFLICT (tenant_id, customer_lead_id) DO UPDATE SET
    terms_days = EXCLUDED.terms_days, limit_paise = EXCLUDED.limit_paise, hold = EXCLUDED.hold,
    hold_reason = EXCLUDED.hold_reason, version = EXCLUDED.version,
    updated_by_membership_id = EXCLUDED.updated_by_membership_id, updated_at = EXCLUDED.updated_at;

-- name: ListCustomerAccountsPage :many
-- The Payments > Customers list: every customer who owes something (an open receivable) or whose account
-- was set (terms, limit or hold), longest overdue first: by the oldest open due date, customers who owe
-- nothing last, then by lead id (keyset). The open part aggregates the company's OPEN receivables only,
-- through the partial idx_orders_receivables_tenant_open_due (predicate `outstanding_paise >= 1`, spelled
-- as the index spells it): bounded by unpaid invoices, never by the invoice history. The accounts are read
-- by their key. restrict_leads narrows both to the caller's lead scope (ADR 0075/0076).
--
-- Cost per page (GOR-M12): every page re-aggregates ALL the company's open receivables (inside the scope)
-- and every set account, then sorts the customers, before the keyset cuts the page: O(open receivables +
-- accounts) per page, not O(page). That is the stated bound: a pharma PCD company keeps a few thousand
-- unpaid invoices open at most; the plan gate (TestCustomerAccounts_ListUsesItsIndexesUnderCustomAndGenericPlans)
-- seeds 12,000 invoices per company, 1,200 of them open over 800 customers, and holds the statement to the
-- partial index with no Seq Scan.
--
-- Opening receivables (migration 20261210040001) are rows of the projection like invoices: an open one is in
-- `open` and ages by its due date. An opening credit (outstanding < 0, an advance received) is never aged:
-- it covers the customer's open openings oldest first, read-side (preflight m16), so the overdue amount and
-- the oldest due date count only what the cover leaves, and it nets the customer's outstanding balance.
-- `credits` reads the company's open credits through the partial idx_orders_receivables_tenant_credits (a
-- credit is an opening imported below zero, at most what it was imported at: an overpayment of an opening
-- or an invoice is ignored, as an order's always was); `cover` is computed once per customer holding one
-- (orders.opening_cover over that customer's openings) and joined to the open rows by document id. A
-- customer who has only a credit is listed too (it owes nothing, so it sorts with those who owe nothing).
WITH credits AS (
    SELECT r.customer_lead_id, SUM(GREATEST(r.outstanding_paise, r.billed_paise))::bigint AS credit_paise
    FROM   orders.receivables r
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    r.billed_paise < 0 AND r.outstanding_paise < 0
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    GROUP  BY r.customer_lead_id
), cover AS MATERIALIZED (
    SELECT oc.document_id, oc.applied_paise
    FROM   credits cr
    CROSS  JOIN LATERAL orders.opening_cover(sqlc.arg('tenant_id'), cr.customer_lead_id) AS oc(document_id, applied_paise)
), open AS (
    SELECT r.customer_lead_id,
           SUM(r.outstanding_paise)::bigint AS outstanding_paise,
           COALESCE(SUM(n.owed) FILTER (WHERE r.due_on < sqlc.arg('overdue_before')::date AND n.owed >= 1), 0)::bigint AS overdue_paise,
           MIN(r.due_on) FILTER (WHERE n.owed >= 1)::date AS oldest_due_on
    FROM   orders.receivables r
    LEFT   JOIN cover c ON c.document_id = r.document_id
    CROSS  JOIN LATERAL (SELECT (r.outstanding_paise - COALESCE(c.applied_paise, 0))::bigint AS owed) n
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    r.outstanding_paise >= 1
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    GROUP  BY r.customer_lead_id
), customers AS (
    SELECT o.customer_lead_id FROM open o
    UNION
    SELECT cr.customer_lead_id FROM credits cr
    UNION
    SELECT a.customer_lead_id
    FROM   orders.customer_accounts a
    WHERE  a.tenant_id = sqlc.arg('tenant_id')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR a.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
)
SELECT c.customer_lead_id,
       (COALESCE(o.outstanding_paise, 0) + COALESCE(cr.credit_paise, 0))::bigint AS outstanding_paise,
       COALESCE(o.overdue_paise, 0)::bigint                      AS overdue_paise,
       o.oldest_due_on,
       COALESCE(o.oldest_due_on, DATE '9999-12-31')::date        AS sort_due_on,
       a.terms_days, a.limit_paise,
       COALESCE(a.hold, 'auto')::text                            AS hold,
       COALESCE(a.hold_reason, '')::text                         AS hold_reason,
       COALESCE(a.version, 0)::bigint                            AS version
FROM   customers c
LEFT   JOIN open o ON o.customer_lead_id = c.customer_lead_id
LEFT   JOIN credits cr ON cr.customer_lead_id = c.customer_lead_id
LEFT   JOIN orders.customer_accounts a ON a.tenant_id = sqlc.arg('tenant_id') AND a.customer_lead_id = c.customer_lead_id
WHERE  (COALESCE(o.oldest_due_on, DATE '9999-12-31'), c.customer_lead_id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid)
ORDER  BY sort_due_on, c.customer_lead_id
LIMIT  sqlc.arg('row_limit');

-- name: InsertCustomerAccountHistory :exec
INSERT INTO orders.customer_account_history (
    id, tenant_id, customer_lead_id, version, terms_days, limit_paise, hold, hold_reason, reason,
    created_by_membership_id, changed_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('customer_lead_id'), sqlc.arg('version'),
    sqlc.narg('terms_days'), sqlc.narg('limit_paise'), sqlc.arg('hold'), sqlc.arg('hold_reason'),
    sqlc.arg('reason'), sqlc.arg('changed_by'), sqlc.arg('changed_at')
);

-- name: CustomerExposure :one
-- What one customer owes or will owe: open receivables (their oldest due date too) and the
-- unpaid part of orders confirmed or packed but not yet invoiced. Each part reads one index.
-- Opening receivables count like invoices (migration 20261210040001); an opening credit (an advance
-- received: an opening imported below zero, at most what it was imported at) nets the receivable part and
-- is never aged; it covers the customer's open openings oldest first (preflight m16, orders.opening_cover
-- over this customer's openings, once), so the oldest due date and the overdue part count only what the
-- cover leaves. An overpayment of an opening or an invoice is ignored, as an order's always was.
-- An invoice opens its receivable by event (orders.invoice_issued.v1, plan 2 Task 3, pre-flight F4): an order with an
-- invoice and no receivable row yet is still counted as unbilled (its own arm, through idx_orders_orders_customer_invoicing,
-- whose predicate bounds it to the open window: invoiced, dispatching or dispatched; migration 20261215010006), so it
-- is counted once, as unbilled and then as owed.
-- The arm never reads a customer's whole order history. Residual gap: a delivered (or completed) order whose
-- orders.invoice_issued.v1 dead-lettered is out of the exposure until the event is replayed (Task 7 makes
-- HandlerOpenInvoiceReceivable replay-safe, so a dead-lettered event replays automatically).
SELECT
    COALESCE((SELECT SUM(CASE WHEN r.outstanding_paise >= 1 THEN r.outstanding_paise ELSE GREATEST(r.outstanding_paise, r.billed_paise) END)
              FROM orders.receivables r
              WHERE r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = sqlc.arg('customer_lead_id')
              AND   (r.outstanding_paise >= 1 OR (r.billed_paise < 0 AND r.outstanding_paise < 0))), 0)::bigint AS receivable_paise,
    owed.oldest_due_on::date AS oldest_due_on,
    owed.overdue_paise::bigint AS overdue_paise,
    (COALESCE((SELECT SUM(GREATEST(o.grand_total_paise - pay.net, 0))
              FROM orders.orders o
              CROSS JOIN LATERAL (
                  SELECT COALESCE(SUM(CASE WHEN p.kind IN ('refund', 'cheque_return') THEN -p.amount_paise ELSE p.amount_paise END), 0)::bigint AS net
                  FROM orders.payments p
                  WHERE p.tenant_id = o.tenant_id AND p.order_id = o.id) pay
              WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.customer_lead_id = sqlc.arg('customer_lead_id')
              AND   o.state IN ('confirmed', 'packed')), 0)::bigint
    + COALESCE((SELECT SUM(GREATEST(o.grand_total_paise - pay.net, 0))
              FROM orders.orders o
              CROSS JOIN LATERAL (
                  SELECT COALESCE(SUM(CASE WHEN p.kind IN ('refund', 'cheque_return') THEN -p.amount_paise ELSE p.amount_paise END), 0)::bigint AS net
                  FROM orders.payments p
                  WHERE p.tenant_id = o.tenant_id AND p.order_id = o.id) pay
              WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.customer_lead_id = sqlc.arg('customer_lead_id')
              AND   o.state IN ('invoiced', 'dispatching', 'dispatched')
              AND   NOT EXISTS (SELECT 1 FROM orders.receivables r
                                WHERE r.tenant_id = o.tenant_id AND r.invoice_id = o.invoice_id)), 0)::bigint)::bigint AS unbilled_paise
FROM (
    SELECT MIN(r.due_on) AS oldest_due_on,
           COALESCE(SUM(n.owed) FILTER (WHERE r.due_on < sqlc.arg('overdue_before')::date), 0) AS overdue_paise
    FROM   orders.receivables r
    LEFT   JOIN orders.opening_cover(sqlc.arg('tenant_id'), sqlc.arg('customer_lead_id')) AS oc(document_id, applied_paise) ON oc.document_id = r.document_id
    CROSS  JOIN LATERAL (SELECT (r.outstanding_paise - COALESCE(oc.applied_paise, 0))::bigint AS owed) n
    WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = sqlc.arg('customer_lead_id')
    AND    r.outstanding_paise >= 1 AND n.owed >= 1) owed;

-- name: InsertImportedCustomerAccounts :exec
-- The accounts of one workbook import chunk (customeraccount.NewImported) through
-- CustomerAccountRepository.AddMany: one multi-row statement for ONE tenant, INSERT ... SELECT FROM
-- unnest, never COPY (ADR 0080: COPY is refused under FORCE RLS). Each is a new customer lead's first
-- account, version 1, hold auto. A missing term or limit travels as -1 and is stored NULL (the company
-- default); the author is a membership or the importing operator's person, the other NULL.
INSERT INTO orders.customer_accounts (
    tenant_id, customer_lead_id, terms_days, limit_paise, hold, hold_reason, version,
    created_by_membership_id, updated_by_membership_id, operator_person_id, updated_at, import_id, source_key
)
SELECT sqlc.arg(tenant_id)::uuid, u.customer_lead_id, NULLIF(u.terms_days, -1), NULLIF(u.limit_paise, -1),
       'auto', '', 1, u.created_by, u.created_by, u.operator_person_id, u.updated_at, u.import_id, u.source_key
FROM   (SELECT unnest(sqlc.arg(customer_lead_ids)::uuid[]) AS customer_lead_id,
               unnest(sqlc.arg(terms_days)::int[]) AS terms_days,
               unnest(sqlc.arg(limit_paise)::bigint[]) AS limit_paise,
               unnest(sqlc.arg(created_by)::uuid[]) AS created_by,
               unnest(sqlc.arg(operator_person_ids)::uuid[]) AS operator_person_id,
               unnest(sqlc.arg(updated_ats)::timestamptz[]) AS updated_at,
               unnest(sqlc.arg(import_ids)::uuid[]) AS import_id,
               unnest(sqlc.arg(source_keys)::text[]) AS source_key) AS u;

-- name: InsertImportedCustomerAccountHistory :exec
-- The history row of each account InsertImportedCustomerAccounts wrote (reason "Imported", version 1),
-- one multi-row statement for the chunk.
INSERT INTO orders.customer_account_history (
    id, tenant_id, customer_lead_id, version, terms_days, limit_paise, hold, hold_reason, reason,
    created_by_membership_id, operator_person_id, changed_at
)
SELECT u.id, sqlc.arg(tenant_id)::uuid, u.customer_lead_id, 1, NULLIF(u.terms_days, -1), NULLIF(u.limit_paise, -1),
       'auto', '', sqlc.arg(reason)::text, u.created_by, u.operator_person_id, u.changed_at
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(customer_lead_ids)::uuid[]) AS customer_lead_id,
               unnest(sqlc.arg(terms_days)::int[]) AS terms_days,
               unnest(sqlc.arg(limit_paise)::bigint[]) AS limit_paise,
               unnest(sqlc.arg(created_by)::uuid[]) AS created_by,
               unnest(sqlc.arg(operator_person_ids)::uuid[]) AS operator_person_id,
               unnest(sqlc.arg(changed_ats)::timestamptz[]) AS changed_at) AS u;

-- name: ListCustomerAccountTerms :many
-- The own credit terms of the accounts among the leads asked that set them (an opening bills import
-- chunk works its missing due dates out from them): a lead missing from the answer is on the company
-- default. Served by the primary key (tenant_id, customer_lead_id); bounded by the leads asked.
SELECT customer_lead_id, terms_days::int AS terms_days
FROM   orders.customer_accounts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    customer_lead_id = ANY(sqlc.arg('customer_lead_ids')::uuid[])
AND    terms_days IS NOT NULL;

-- name: ListCustomerAccountLeadIDs :many
-- The customers among the leads asked that have an account (an import judges a row against it before
-- it writes). Served by the primary key (tenant_id, customer_lead_id); bounded by the leads asked.
SELECT customer_lead_id
FROM   orders.customer_accounts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    customer_lead_id = ANY(sqlc.arg('customer_lead_ids')::uuid[]);

-- name: ListCustomerAccountsBySourceKeys :many
-- The accounts among the keys asked that carry one as their source key (an import's "known keys", the
-- spec's already_there): the key, the customer lead (the account's id) and the import that landed it.
-- Served by uq_orders_customer_accounts_source_key; bounded by the keys asked (at most a chunk).
SELECT source_key::text AS source_key, customer_lead_id, import_id
FROM   orders.customer_accounts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    source_key = ANY(sqlc.arg('source_keys')::text[]);
