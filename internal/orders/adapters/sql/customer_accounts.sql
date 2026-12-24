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
-- The Payments > Customers list: every customer who owes something (an open receivable), holds credit to apply or
-- whose account was set (terms, limit or hold), longest overdue first: by the oldest open due date, customers who owe
-- nothing last, then by lead id (keyset). The open part aggregates the company's OPEN receivables only,
-- through the partial idx_orders_receivables_tenant_open_due (predicate `outstanding_paise >= 1`, spelled
-- as the index spells it): bounded by unpaid bills, never by the invoice history. The accounts are read
-- by their key. restrict_leads narrows every arm to the caller's lead scope (ADR 0075/0076).
--
-- Cost per page (GOR-M12): every page re-aggregates ALL the company's open receivables (inside the scope)
-- and every set account, then sorts the customers, before the keyset cuts the page: O(open receivables +
-- credits + accounts) per page, not O(page). That is the stated bound: a pharma PCD company keeps a few thousand
-- unpaid invoices open at most; the plan gate (TestCustomerAccounts_ListUsesItsIndexesUnderCustomAndGenericPlans)
-- holds the statement to the partial indexes with no Seq Scan.
--
-- The stored settlement (plan 2 Task 11): `open` is gross, bill-wise (each bill at its stored outstanding, net of the
-- credit applied to it), and the overdue part and the oldest due date are the bills'. A customer holding credit to
-- apply is listed even when it owes nothing (F20): one arm from each partial index of the credit, the receipts with
-- money on account (idx_orders_receipts_customer_on_account, its predicate spelled as the index spells it) and the
-- receivables below zero (idx_orders_receivables_tenant_credits). The page is cut first (the keyset and the LIMIT,
-- `page`), and only then each page row reads its credit to apply (orders.customer_credit_to_apply_paise, two key
-- probes, once per row: the OFFSET 0 keeps the call in its own subquery); outstanding_paise is the net balance,
-- open less the credit to apply (negative: the customer is in credit).
--
-- The filters (hold, has_overdue, over_limit) judge the same aggregate before the page is cut; over_limit is the row's
-- net outstanding above the customer's own limit, else the company's (default_limit_paise).
--
-- by_outstanding orders by the net balance, largest first (keyset cursor_paise, then lead id, both descending).
-- shortcut: that order reads the credit to apply of EVERY listed customer before the page is cut (two key probes
-- each), store the net balance per customer when a company's list outgrows a few thousand.
WITH open AS (
    SELECT r.customer_lead_id,
           SUM(r.outstanding_paise)::bigint AS open_paise,
           COALESCE(SUM(r.outstanding_paise) FILTER (WHERE r.due_on < sqlc.arg('overdue_before')::date), 0)::bigint AS overdue_paise,
           MIN(r.due_on)::date AS oldest_due_on
    FROM   orders.receivables r
    WHERE  r.tenant_id = sqlc.arg('tenant_id')
    AND    r.outstanding_paise >= 1
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR r.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    GROUP  BY r.customer_lead_id
), customers AS (
    SELECT o.customer_lead_id FROM open o
    UNION
    SELECT v.customer_lead_id
    FROM   orders.receivables v
    WHERE  v.tenant_id = sqlc.arg('tenant_id')
    AND    v.outstanding_paise < 0
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR v.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    UNION
    SELECT c.customer_lead_id
    FROM   orders.receipts c
    WHERE  c.tenant_id = sqlc.arg('tenant_id')
    AND    c.on_account_paise > 0 AND c.cancelled_at IS NULL AND c.earmark NOT IN ('pending', 'held')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR c.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
    UNION
    SELECT a.customer_lead_id
    FROM   orders.customer_accounts a
    WHERE  a.tenant_id = sqlc.arg('tenant_id')
    AND    (NOT sqlc.arg('restrict_leads')::boolean OR a.customer_lead_id = ANY(sqlc.arg('lead_ids')::uuid[]))
), page AS (
    SELECT c.customer_lead_id,
           COALESCE(o.open_paise, 0)::bigint                    AS open_paise,
           COALESCE(o.overdue_paise, 0)::bigint                 AS overdue_paise,
           o.oldest_due_on,
           COALESCE(o.oldest_due_on, DATE '9999-12-31')::date   AS sort_due_on,
           a.terms_days, a.limit_paise,
           COALESCE(a.hold, 'auto')::text                       AS hold,
           COALESCE(a.hold_reason, '')::text                    AS hold_reason,
           COALESCE(a.version, 0)::bigint                       AS version,
           n.net_paise
    FROM   customers c
    LEFT   JOIN open o ON o.customer_lead_id = c.customer_lead_id
    LEFT   JOIN orders.customer_accounts a ON a.tenant_id = sqlc.arg('tenant_id') AND a.customer_lead_id = c.customer_lead_id
    CROSS  JOIN LATERAL (
        -- 0 unless ordering by it, so the due-date order never calls the function here
        SELECT CASE WHEN sqlc.arg('by_outstanding')::boolean
                    THEN COALESCE(o.open_paise, 0) - orders.customer_credit_to_apply_paise(sqlc.arg('tenant_id'), c.customer_lead_id)
                    ELSE 0 END::bigint AS net_paise
        OFFSET 0) n
    WHERE  CASE WHEN sqlc.arg('by_outstanding')::boolean
                THEN (n.net_paise, c.customer_lead_id) < (sqlc.arg('cursor_paise')::bigint, sqlc.arg('cursor_id')::uuid)
                ELSE (COALESCE(o.oldest_due_on, DATE '9999-12-31'), c.customer_lead_id) > (sqlc.arg('cursor_due_on')::date, sqlc.arg('cursor_id')::uuid)
           END
    AND    (sqlc.narg('hold')::text IS NULL OR COALESCE(a.hold, 'auto') = sqlc.narg('hold')::text)
    AND    (NOT COALESCE(sqlc.narg('has_overdue')::boolean, false) OR COALESCE(o.overdue_paise, 0) > 0)
    AND    (NOT COALESCE(sqlc.narg('over_limit')::boolean, false)
            -- the credit is read only for a customer whose open bills alone pass a limit (0 is no limit)
            OR CASE WHEN COALESCE(a.limit_paise, sqlc.narg('default_limit_paise')::bigint) > 0
                     AND o.open_paise > COALESCE(a.limit_paise, sqlc.narg('default_limit_paise')::bigint)
                    THEN o.open_paise - orders.customer_credit_to_apply_paise(sqlc.arg('tenant_id'), c.customer_lead_id)
                         > COALESCE(a.limit_paise, sqlc.narg('default_limit_paise')::bigint)
                    ELSE false END)
    ORDER  BY n.net_paise DESC, CASE WHEN sqlc.arg('by_outstanding')::boolean THEN c.customer_lead_id END DESC,
              sort_due_on, c.customer_lead_id
    LIMIT  sqlc.arg('row_limit')
)
SELECT p.customer_lead_id,
       (p.open_paise - k.credit_to_apply_paise)::bigint AS outstanding_paise,
       k.credit_to_apply_paise,
       p.overdue_paise,
       p.oldest_due_on,
       p.sort_due_on,
       p.terms_days, p.limit_paise, p.hold, p.hold_reason, p.version
FROM   page p
CROSS  JOIN LATERAL (
    SELECT orders.customer_credit_to_apply_paise(sqlc.arg('tenant_id'), p.customer_lead_id)::bigint AS credit_to_apply_paise
    OFFSET 0) k
ORDER  BY p.net_paise DESC, CASE WHEN sqlc.arg('by_outstanding')::boolean THEN p.customer_lead_id END DESC,
          p.sort_due_on, p.customer_lead_id;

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
-- What one customer owes or will owe and what stands to their credit: open receivables (their oldest due date too),
-- the unpaid part of orders confirmed or packed but not yet invoiced, and the credit to apply. Each part reads one index.
-- Opening receivables count like invoices (migration 20261210040001). The stored settlement (plan 2 Task 11, F5): the
-- receivable part is the open bills gross, each at its stored outstanding (net of the credit applied to it), and the
-- overdue part and the oldest due date are the bills' (ageing, Home and the due alerts stay bill-wise). The credit not
-- applied yet (a receipt on account, an opening credit, an overpaid invoice) is its own column, credit_to_apply_paise
-- (orders.customer_credit_to_apply_paise, the one statement of it): the gate nets the exposure by it and covers the
-- overdue part with it (plan 2 Task 12).
-- Unbilled: a confirmed or packed order (idx_orders_orders_customer_unbilled) is its total less its net payments (a
-- refund or a cheque return takes away; a transfer out is only on a cancelled order never invoiced) and less the
-- receipts it holds as its token (idx_orders_receipts_order_earmarked, F22: a held token is the order's money, never the
-- customer's credit to apply).
-- An invoice opens its receivable by event (orders.invoice_issued.v1, plan 2 Task 3, pre-flight F4): an order with an
-- invoice and no receivable row yet is still counted as unbilled (its own arm, through idx_orders_orders_customer_invoicing,
-- whose predicate bounds it to the open window: invoiced, dispatching or dispatched; migration 20261217010006), so it
-- is counted once, as unbilled and then as owed.
-- The arm never reads a customer's whole order history. Residual gap: a delivered (or completed) order whose
-- orders.invoice_issued.v1 dead-lettered is out of the exposure until the event is replayed (Task 7 makes
-- HandlerOpenInvoiceReceivable replay-safe, so a dead-lettered event replays automatically).
SELECT
    COALESCE(owed.open_paise, 0)::bigint AS receivable_paise,
    owed.oldest_due_on::date AS oldest_due_on,
    owed.overdue_paise::bigint AS overdue_paise,
    (COALESCE((SELECT SUM(GREATEST(o.grand_total_paise - pay.net - held.paise, 0))
              FROM orders.orders o
              CROSS JOIN LATERAL (
                  SELECT COALESCE(SUM(CASE WHEN p.kind IN ('refund', 'cheque_return') THEN -p.amount_paise ELSE p.amount_paise END), 0)::bigint AS net
                  FROM orders.payments p
                  WHERE p.tenant_id = o.tenant_id AND p.order_id = o.id) pay
              CROSS JOIN LATERAL (
                  SELECT COALESCE(SUM(r.amount_paise), 0)::bigint AS paise
                  FROM orders.receipts r
                  WHERE r.tenant_id = o.tenant_id AND r.order_id = o.id AND r.earmark = 'held' AND r.cancelled_at IS NULL) held
              WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.customer_lead_id = sqlc.arg('customer_lead_id')
              AND   o.state IN ('confirmed', 'packed')), 0)::bigint
    + COALESCE((SELECT SUM(GREATEST(o.grand_total_paise - pay.net - held.paise, 0))
              FROM orders.orders o
              CROSS JOIN LATERAL (
                  SELECT COALESCE(SUM(CASE WHEN p.kind IN ('refund', 'cheque_return') THEN -p.amount_paise ELSE p.amount_paise END), 0)::bigint AS net
                  FROM orders.payments p
                  WHERE p.tenant_id = o.tenant_id AND p.order_id = o.id) pay
              CROSS JOIN LATERAL (
                  SELECT COALESCE(SUM(r.amount_paise), 0)::bigint AS paise
                  FROM orders.receipts r
                  WHERE r.tenant_id = o.tenant_id AND r.order_id = o.id AND r.earmark = 'held' AND r.cancelled_at IS NULL) held
              WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.customer_lead_id = sqlc.arg('customer_lead_id')
              AND   o.state IN ('invoiced', 'dispatching', 'dispatched')
              AND   NOT EXISTS (SELECT 1 FROM orders.receivables r
                                WHERE r.tenant_id = o.tenant_id AND r.invoice_id = o.invoice_id)), 0)::bigint)::bigint AS unbilled_paise,
    orders.customer_credit_to_apply_paise(sqlc.arg('tenant_id'), sqlc.arg('customer_lead_id'))::bigint AS credit_to_apply_paise
FROM (
    SELECT SUM(r.outstanding_paise) AS open_paise,
           MIN(r.due_on) AS oldest_due_on,
           COALESCE(SUM(r.outstanding_paise) FILTER (WHERE r.due_on < sqlc.arg('overdue_before')::date), 0) AS overdue_paise
    FROM   orders.receivables r
    WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.customer_lead_id = sqlc.arg('customer_lead_id')
    AND    r.outstanding_paise >= 1) owed;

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
