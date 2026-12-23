-- Test-support probes for the wired (host) http tests: counts and reads of other modules' tables, taken as the schema owner
-- or in the company's transaction. ADR 0004: tests go through sqlc too. Test support only; never used by production code.

-- name: CountDistributionPicks :one
SELECT count(*) FROM crm.distribution_picks;

-- name: CountOpeningReceivablesOfTenant :one
SELECT count(*) FROM orders.opening_receivables WHERE tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: ListOpeningReceivableNumbers :many
SELECT number, id::text AS id FROM orders.opening_receivables WHERE tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: CountCreditApplicationsOfTenant :one
SELECT count(*) FROM orders.credit_applications WHERE tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: CountCreditApplicationsByMember :one
SELECT count(*) FROM orders.credit_applications WHERE tenant_id = sqlc.arg(tenant_id)::uuid AND created_by_membership_id = sqlc.arg(member_id)::uuid;

-- name: CountCreditApplicationsByOperatorWithoutMember :one
SELECT count(*) FROM orders.credit_applications
WHERE tenant_id = sqlc.arg(tenant_id)::uuid AND operator_person_id = sqlc.arg(person_id)::uuid AND created_by_membership_id IS NULL;

-- name: CountOpeningCreditsOverdrawn :one
SELECT count(*) FROM orders.receivables
WHERE tenant_id = sqlc.arg(tenant_id)::uuid AND document_kind = 'opening' AND outstanding_paise < -1000;

-- name: SumOpeningReceivablesOutstanding :one
SELECT coalesce(sum(outstanding_paise), 0)::bigint FROM orders.receivables
WHERE tenant_id = sqlc.arg(tenant_id)::uuid AND opening_receivable_id IS NOT NULL;

-- name: CountOpeningDifferencesOfImport :one
SELECT count(*) FROM orders.opening_receivables WHERE import_id = sqlc.arg(import_id)::uuid AND kind = 'difference' AND open_paise = -50000;

-- name: CountOpenInboxRowsOfImport :one
SELECT count(*) FROM imports.inbox_rows WHERE import_id = sqlc.arg(import_id)::uuid AND status = 'open';

-- name: CountStockRequestsOfSource :one
SELECT count(*) FROM inventory.stock_requests WHERE source_id = sqlc.arg(source_id)::text;

-- name: CountCommandIdempotency :one
SELECT count(*) FROM common.command_idempotency;

-- name: ListAuditRowsOfRoute :many
-- One request's audit rows, oldest first: the rows naming the route whose path value (when a name is given) is value.
SELECT action, coalesce(user_id::text, '')::text AS user_id, coalesce(tenant_id::text, '')::text AS tenant_id, succeeded,
       coalesce(failure_reason, '')::text AS failure_reason, coalesce(act_operator_id::text, '')::text AS act_operator_id,
       coalesce(act_reason, '')::text AS act_reason, coalesce(correlation_id::text, '')::text AS correlation_id, payload,
       coalesce(act_session_id::text, '')::text AS act_session_id
FROM   common.audit_log_entry
WHERE  payload->>'route' = sqlc.arg(route)::text AND (sqlc.arg(name)::text = '' OR payload->'path_ids'->>sqlc.arg(name)::text = sqlc.arg(value)::text)
ORDER  BY occurred_at_utc, id;

-- name: HoldMembershipLoginLock :one
-- Takes the member's login row lock (the first lock of the known-device login) and holds it to the end of the transaction.
SELECT 1::int AS held FROM identity.membership_logins WHERE membership_id = sqlc.arg(member_id)::uuid FOR NO KEY UPDATE;

-- name: BackendPid :one
SELECT pg_backend_pid()::int AS pid;

-- name: DeleteLoginDeviceTrustOfMember :execrows
DELETE FROM identity.login_device_trust WHERE membership_id = sqlc.arg(member_id)::uuid;

-- name: AgeMemberHandover :exec
UPDATE identity.member_handovers SET created_at = now() - interval '20 minutes' WHERE id = sqlc.arg(id)::uuid;

-- name: CountHandoverRetriesByMember :one
SELECT count(*) FROM identity.member_handover_retries WHERE handover_id = sqlc.arg(handover_id)::uuid AND created_by_membership_id = sqlc.arg(member_id)::uuid;

-- name: ListOpeningAlertTiersByKind :many
SELECT o.kind, count(r.alert_tier)::int AS alerted
FROM orders.opening_receivables o
LEFT JOIN orders.receivables r ON r.tenant_id = o.tenant_id AND r.document_kind = 'opening' AND r.document_id = o.id
WHERE o.tenant_id = sqlc.arg(tenant_id)::uuid GROUP BY o.kind;

-- name: WorkbookBooks :one
-- The company's stock and balances, read off the ledgers (the workbook import http).
SELECT
    (SELECT count(*) FROM inventory.stock_movements WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS movements,
    (SELECT coalesce(sum(quantity_on_hand), 0) FROM inventory.batches WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS on_hand,
    (SELECT count(*) FROM orders.opening_receivables WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS receivables,
    (SELECT coalesce(sum(open_paise), 0) FROM orders.opening_receivables WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS receivable_paise,
    (SELECT count(*) FROM purchase.opening_payables WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS payables,
    (SELECT coalesce(sum(open_paise), 0) FROM purchase.opening_payables WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS payable_paise,
    (SELECT count(*) FROM imports.claimed_keys WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS claims,
    (SELECT count(*) FROM purchase.suppliers WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS suppliers,
    (SELECT count(*) FROM inventory.products WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS products,
    (SELECT count(*) FROM inventory.batches WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS batches,
    (SELECT count(*) FROM orders.customer_accounts WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS customers,
    (SELECT count(*) FROM imports.inbox_rows WHERE tenant_id = sqlc.arg(tenant_id)::uuid)::bigint AS held,
    (SELECT count(*) FROM crm.crm_leads WHERE tenant_id = sqlc.arg(tenant_id)::uuid AND source_key IS NOT NULL)::bigint AS leads;

-- name: AnalyzeDatabase :exec
-- Planner statistics the way autovacuum collects them; the schema owner only (the application role does not own the tables).
ANALYZE;

-- name: SeedPerfApprovalPersons :exec
INSERT INTO identity.persons (id, email, first_name, last_name, created_at)
SELECT md5('perf-req-p' || g)::uuid, 'perf-req-' || g || 'sqlc.arg(perf).test', 'Req', 'Uester' || g, now()
FROM generate_series(1, sqlc.arg(requesters)::int) g;

-- name: SeedPerfApprovalMemberships :exec
INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
SELECT md5('perf-req-m' || g)::uuid, md5('perf-req-p' || g)::uuid, sqlc.arg(tenant_id)::uuid, 'active', now() - interval '400 days'
FROM generate_series(1, sqlc.arg(requesters)::int) g;

-- name: SeedPerfApprovalRequests :exec
INSERT INTO identity.permission_requests (id, tenant_id, requester_membership_id, permission_constant, duration_days, reason, state, created_at, updated_at)
SELECT gen_random_uuid(), sqlc.arg(tenant_id)::uuid, md5('perf-req-m' || g)::uuid, p.name, 7, 'needed for the quarterly close', 'pending',
       now() - ((g * 3 + p.k) * interval '7 minutes'), now()
FROM generate_series(1, sqlc.arg(requesters)::int) g
CROSS JOIN (VALUES ('crm.leads.read', 0), ('crm.leads.read_all', 1), ('crm.leads.assign', 2)) AS p(name, k);

-- name: SeedBigImportOpenings :exec
-- One import of sqlc.arg(customers) customers, foreign keys being off: per customer an on-account credit of 10.00 and two bills of 6.00.
INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days, open_paise, import_id,
        created_at, created_by_membership_id)
SELECT md5(sqlc.arg(tenant_id)::text || 'op' || s.g)::uuid, sqlc.arg(tenant_id)::uuid, md5(sqlc.arg(tenant_id)::text || 'c' || s.j)::uuid,
       CASE WHEN s.m = 0 THEN 'on_account' ELSE 'bill' END, CASE WHEN s.m = 0 THEN 'OA-' ELSE 'B-' END || s.g,
       current_date - 200 + s.m, current_date - 200 + s.m + CASE WHEN s.m = 0 THEN 0 ELSE 30 END, CASE WHEN s.m = 0 THEN 0 ELSE 30 END,
       CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, sqlc.arg(import_id)::uuid, now(), sqlc.arg(member_id)::uuid
FROM (SELECT g, g % 3 AS m, g / 3 AS j FROM generate_series(0, sqlc.arg(customers)::int * 3 - 1) g) s;

-- name: SeedBigImportReceivables :exec
INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
SELECT sqlc.arg(tenant_id)::uuid, md5(sqlc.arg(tenant_id)::text || 'op' || s.g)::uuid, md5(sqlc.arg(tenant_id)::text || 'c' || s.j)::uuid,
       CASE WHEN s.m = 0 THEN 'OA-' ELSE 'B-' END || s.g, now(), CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, 0, 0,
       CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, now(), sqlc.arg(member_id)::uuid, current_date - 170 + s.m
FROM (SELECT g, g % 3 AS m, g / 3 AS j FROM generate_series(0, sqlc.arg(customers)::int * 3 - 1) g) s;

-- name: ReplicaRole :exec
-- Foreign-key triggers and rules off for this owner connection (a bulk seed of a graph it does not build).
SELECT set_config('session_replication_role', 'replica', false);

-- name: NaiveReceivablesOwed :one
-- What the Home would read WITHOUT the receivables projection: owed per invoice from the invoices, payments and credit notes.
SELECT COALESCE(sum(i.grand_total_paise - COALESCE(p.net, 0) - COALESCE(c.total, 0)), 0)::bigint AS owed
FROM orders.invoices i
LEFT JOIN (SELECT order_id, sum(CASE WHEN kind = 'refund' THEN -amount_paise ELSE amount_paise END) AS net
           FROM orders.payments WHERE tenant_id = sqlc.arg(tenant_id)::uuid GROUP BY order_id) p ON p.order_id = i.order_id
LEFT JOIN (SELECT invoice_id, sum(amount_paise) AS total FROM orders.credit_notes WHERE tenant_id = sqlc.arg(tenant_id)::uuid GROUP BY invoice_id) c ON c.invoice_id = i.id
WHERE i.tenant_id = sqlc.arg(tenant_id)::uuid AND i.grand_total_paise - COALESCE(p.net, 0) - COALESCE(c.total, 0) > 0;
