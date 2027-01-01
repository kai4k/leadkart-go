-- Test-only owner seeds, probes and reads of the orders adapters' integration tests (files import_credits .. token_saga).
-- Run as the schema owner (RLS bypassed); the tests that need row-level security read through the module's own queries instead.
-- ADR 0004: the tests write no SQL of their own. Every uuid is passed as text and cast here.

-- name: OrdersIZReplicaRole :exec
-- Foreign-key triggers off for this owner connection: the plan gates seed rows of a graph they do not build.
SELECT set_config('session_replication_role', 'replica', false);

-- name: OrdersIZLockTimeout200ms :exec
-- A row lock that cannot be had fails in 200ms (SQLSTATE 55P03) for the rest of the transaction.
SELECT set_config('lock_timeout', '200ms', true);

-- name: OrdersIZBackendPid :one
SELECT pg_backend_pid()::int AS pid;

-- name: OrdersIZCurrentDate :one
SELECT current_date::text AS today;

-- name: OrdersIZCustomerCreditToApply :one
SELECT orders.customer_credit_to_apply_paise(sqlc.arg(tenant_id)::text::uuid, sqlc.arg(customer_lead_id)::text::uuid)::bigint AS paise;

-- name: OrdersIZSeedInvoiceReceivable :exec
-- A LeadKart invoice's receivable owing 500: the kind of document an import's proposal must never read.
INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise,
        received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
VALUES (sqlc.arg(tenant_id)::text::uuid, gen_random_uuid(), gen_random_uuid(), sqlc.arg(customer_lead_id)::text::uuid, 'INV/1', now(), 500, 0, 0, 500, now(), gen_random_uuid(), current_date);

-- name: OrdersIZDeleteReceivablesOfTenant :exec
DELETE FROM orders.receivables WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid;

-- name: OrdersIZSeedImportOpenings :exec
-- 5 companies of 3 imports each, 600 customers an import: per customer an opening credit (on account, -1,000) and two bills.
INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days, open_paise, import_id,
        created_at, created_by_membership_id)
SELECT md5(sqlc.arg(seed)::text || 'op' || s.g)::uuid, md5(sqlc.arg(seed)::text || s.k)::uuid, md5(sqlc.arg(seed)::text || 'c' || s.k || '-' || s.j)::uuid,
       CASE WHEN s.m = 0 THEN 'on_account' ELSE 'bill' END, CASE WHEN s.m = 0 THEN 'OA-' ELSE 'B-' END || s.g,
       current_date - 200 + s.m, current_date - 200 + s.m + CASE WHEN s.m = 0 THEN 0 ELSE 30 END, CASE WHEN s.m = 0 THEN 0 ELSE 30 END,
       CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, md5(sqlc.arg(seed)::text || 'imp' || s.k || '-' || s.i)::uuid, now(), gen_random_uuid()
FROM (SELECT g, g % 3 AS m, (g / 3) % 600 AS j, (g / 1800) % 3 AS i, g / 5400 AS k FROM generate_series(0, 26999) g) s;

-- name: OrdersIZSeedImportReceivables :exec
INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
SELECT md5(sqlc.arg(seed)::text || s.k)::uuid, md5(sqlc.arg(seed)::text || 'op' || s.g)::uuid, md5(sqlc.arg(seed)::text || 'c' || s.k || '-' || s.j)::uuid,
       CASE WHEN s.m = 0 THEN 'OA-' ELSE 'B-' END || s.g, now(), CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, 0, 0,
       CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, now(), gen_random_uuid(), current_date - 170 + s.m
FROM (SELECT g, g % 3 AS m, (g / 3) % 600 AS j, (g / 1800) % 3 AS i, g / 5400 AS k FROM generate_series(0, 26999) g) s;

-- name: OrdersIZCountImportOpenings :one
SELECT count(*) FROM orders.opening_receivables WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND import_id = sqlc.arg(import_id)::text::uuid;

-- name: OrdersIZSeedStaleInvoiceApplied :exec
-- A projection that says 3,000 more was set against the invoice than its applications, and 1,000 of its own credit used.
UPDATE orders.receivables SET applied_in_paise = applied_in_paise + 3000, applied_out_paise = applied_out_paise + 1000,
	outstanding_paise = outstanding_paise - 3000 + 1000
WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND invoice_id = sqlc.arg(invoice_id)::text::uuid;

-- name: OrdersIZSeedOpeningApplied :exec
-- An opening receivable's row that says `applied` was applied in, whatever its applications say.
UPDATE orders.receivables SET applied_in_paise = sqlc.arg(applied)::bigint,
	outstanding_paise = outstanding_paise - sqlc.arg(applied)::bigint
WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND opening_receivable_id = sqlc.arg(opening_receivable_id)::text::uuid;

-- name: OrdersIZReadInvoiceAuthors :many
-- An absent author reads as the empty string.
SELECT COALESCE(issued_by_membership_id::text, '')::text AS membership, COALESCE(issued_by_operator_person_id::text, '')::text AS person
FROM orders.invoices WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND id = sqlc.arg(invoice_id)::text::uuid;

-- name: OrdersIZReadLedgerAuthors :many
SELECT COALESCE(created_by_membership_id::text, '')::text AS membership, COALESCE(created_by_operator_person_id::text, '')::text AS person
FROM orders.sales_ledger WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND source_id = sqlc.arg(invoice_id)::text::uuid;

-- name: OrdersIZReadReceivableAuthors :many
SELECT COALESCE(created_by_membership_id::text, '')::text AS membership, COALESCE(operator_person_id::text, '')::text AS person
FROM orders.receivables WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND invoice_id = sqlc.arg(invoice_id)::text::uuid;

-- name: OrdersIZCountReceivablesOfOrder :one
SELECT count(*) FROM orders.receivables WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND order_id = sqlc.arg(order_id)::text::uuid;

-- name: OrdersIZCountInvoiceApplications :one
SELECT count(*) FROM orders.credit_applications WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND target_kind = 'invoice' AND target_id = sqlc.arg(invoice_id)::text::uuid;

-- name: OrdersIZReadOpeningReceivableRow :one
-- What the number fill writes onto an opening's receivable row.
SELECT invoice_number, applied_in_paise, outstanding_paise FROM orders.receivables
WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND opening_receivable_id = sqlc.arg(opening_receivable_id)::text::uuid;

-- name: OrdersIZReadReceivableColumns :one
SELECT received_paise, applied_in_paise, applied_out_paise, outstanding_paise
FROM orders.receivables WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND document_id = sqlc.arg(document_id)::text::uuid;

-- name: OrdersIZSeedWriteOffRequest :exec
INSERT INTO orders.approval_requests (id, tenant_id, kind, order_id, invoice_id, requested_value,
	limit_at_request, created_by_membership_id, requester_rank, reason, state, created_at, subject_ref, customer_lead_id)
VALUES (sqlc.arg(id)::text::uuid, sqlc.arg(tenant_id)::text::uuid, 'write_off', sqlc.arg(order_id)::text::uuid, sqlc.arg(invoice_id)::text::uuid, 800, 500,
	sqlc.arg(membership_id)::text::uuid, 50, 'short payment on delivery', 'pending', now(), 'SO-1', sqlc.arg(customer_lead_id)::text::uuid);

-- name: OrdersIZKeyShareCheque :one
-- A foreign-key check naming the row takes FOR KEY SHARE: it must not wait for the row's writer.
SELECT 1::int AS locked FROM orders.cheques WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND id = sqlc.arg(id)::text::uuid FOR KEY SHARE;

-- name: OrdersIZKeyShareDepositSlip :one
SELECT 1::int AS locked FROM orders.deposit_slips WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND id = sqlc.arg(id)::text::uuid FOR KEY SHARE;

-- name: OrdersIZKeyShareApprovalRequest :one
SELECT 1::int AS locked FROM orders.approval_requests WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND id = sqlc.arg(id)::text::uuid FOR KEY SHARE;

-- name: OrdersIZKeyShareOrder :one
SELECT 1::int AS locked FROM orders.orders WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND id = sqlc.arg(id)::text::uuid FOR KEY SHARE;

-- name: OrdersIZSeedOrderNumbersGate :exec
-- 40,000 orders: 30,000 of the company md5('on0'), the rest of four others.
INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, created_at, created_by_membership_id, number_seq, seller_membership_id,
	                           company_state_code, place_of_supply, round_off_rule)
SELECT gen_random_uuid(), CASE WHEN g <= 30000 THEN md5('on0')::uuid ELSE md5('on' || (1 + g % 4))::uuid END,
       gen_random_uuid(), gen_random_uuid(), 'confirmed', now() - (g || ' minutes')::interval, gen_random_uuid(), g, gen_random_uuid(),
       '29', '29', false
FROM generate_series(1, 40000) g;

-- name: OrdersIZNewestOrderIDs :many
SELECT id::text AS id FROM orders.orders WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid ORDER BY created_at DESC LIMIT 50;

-- name: OrdersIZSeedSortedOrder :exec
-- An invoiced or dispatched order otherwise takes the whole fulfilment flow.
INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, created_at,
	created_by_membership_id, number_seq, seller_membership_id, company_state_code, place_of_supply, round_off_rule,
	grand_total_paise, subtotal_paise, invoice_id, dispatched_at)
VALUES (sqlc.arg(id)::text::uuid, sqlc.arg(tenant_id)::text::uuid, gen_random_uuid(), gen_random_uuid(), sqlc.arg(state)::text, sqlc.arg(created_at)::timestamptz,
	gen_random_uuid(), sqlc.arg(number_seq)::bigint, gen_random_uuid(), '29', '29', false, sqlc.arg(amount)::bigint, sqlc.arg(amount)::bigint,
	sqlc.narg(invoice_id)::text::uuid, sqlc.narg(dispatched_at)::timestamptz);

-- name: OrdersIZInsertPaymentOfOrder :exec
-- The database's own foreign-key refusal: the repository's insert reads the order and so never reaches the constraint.
INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at,
	recorded_by_membership_id, customer_lead_id)
VALUES (sqlc.arg(id)::text::uuid, sqlc.arg(tenant_id)::text::uuid, sqlc.arg(order_id)::text::uuid, 'refund', 'upi', 25000, now(), now(),
	sqlc.arg(membership_id)::text::uuid, sqlc.arg(customer_lead_id)::text::uuid);

-- name: OrdersIZInsertReceiptWithAuthors :exec
-- The author CHECK (chk_orders_receipts_one_author) is the database's own guard behind the domain.
INSERT INTO orders.receipts
	(seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, reference, received_on, notes, on_account_paise, refunded_paise,
	 earmark, earmark_reason, version, created_at, created_by_membership_id, operator_person_id)
VALUES ('{}', '{}', sqlc.arg(id)::text::uuid, sqlc.arg(tenant_id)::text::uuid, sqlc.arg(number_seq)::bigint, sqlc.arg(customer_lead_id)::text::uuid, 1000, 'upi', '', current_date, '', 1000, 0,
	'none', '', 0, now(), sqlc.narg(membership_id)::text::uuid, sqlc.narg(operator_person_id)::text::uuid);

-- name: OrdersIZSeedOmrOrders :exec
-- order g is company g % 5's, of customer md5(seed || 'c' || g % 400), invoiced by md5(seed || 'inv' || g)
INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise,
        grand_total_paise, number_seq, invoice_id, confirmed_at, packed_at, invoiced_at, created_at, created_by_membership_id,
        seller_membership_id, company_state_code, place_of_supply, round_off_rule)
SELECT md5(sqlc.arg(seed)::text || 'ord' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, gen_random_uuid(), md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid,
       'invoiced', '[]'::jsonb, 1000, 0, 1000, g + 1, md5(sqlc.arg(seed)::text || 'inv' || g)::uuid, now() - interval '3 days',
       now() - interval '2 days', now() - interval '1 day', now() - interval '4 days', gen_random_uuid(), gen_random_uuid(), '29', '29', false
FROM generate_series(0, 29999) g;

-- name: OrdersIZSeedOmrReceivables :exec
INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
SELECT md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'inv' || g)::uuid, md5(sqlc.arg(seed)::text || 'ord' || g)::uuid,
       md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid, 'INV/' || g, now(), 1000, 0, 0, 1000, now(), gen_random_uuid(), current_date + 30
FROM generate_series(0, 29999) g;

-- name: OrdersIZSeedOmrReceipts :exec
-- receipt g: a third with no order, a third applied to theirs, a third pending, held or released by turns
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, order_id,
        earmark, earmark_reason, created_at, created_by_membership_id)
SELECT '{}', '{}', md5(sqlc.arg(seed)::text || 'r' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, g + 1, md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid, 100, 'upi',
       current_date - (g % 300), 100,
       CASE WHEN g % 3 = 0 THEN NULL ELSE md5(sqlc.arg(seed)::text || 'ord' || (g % 30000))::uuid END,
       CASE WHEN g % 3 = 0 THEN 'none' WHEN g % 3 = 1 THEN 'applied' ELSE (ARRAY['pending', 'held', 'released'])[1 + (g / 3) % 3] END,
       CASE WHEN g % 3 = 2 AND (g / 3) % 3 = 2 THEN 'order_cancelled' ELSE '' END,
       now() - (g || ' minutes')::interval, gen_random_uuid()
FROM generate_series(0, 89999) g;

-- name: OrdersIZSeedOmrPayments :exec
INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id,
        cheque_id, cheque_presentation, external_reference, customer_lead_id)
SELECT md5(sqlc.arg(seed)::text || 'pay' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'ord' || (g % 30000))::uuid,
       CASE WHEN g % 33 = 0 THEN 'cheque_return' WHEN g % 7 = 0 AND g % 3 <> 0 THEN 'refund' ELSE 'full' END,
       CASE WHEN g % 3 = 0 THEN 'cheque' ELSE 'neft' END, 100, now() - (g || ' minutes')::interval, now(), gen_random_uuid(),
       CASE WHEN g % 3 = 0 THEN md5(sqlc.arg(seed)::text || 'pchq' || (g / 33))::uuid
            WHEN g % 7 <> 0 THEN md5(sqlc.arg(seed)::text || 'pchq-line' || g)::uuid END,
       CASE WHEN g % 3 = 0 OR g % 7 <> 0 THEN 1 END,
       CASE WHEN g % 3 <> 0 AND g % 2 = 0 THEN 'UTR-' || g ELSE '' END,
       md5(sqlc.arg(seed)::text || 'c' || ((g % 30000) % 400))::uuid
FROM generate_series(0, 59999) g;

-- name: OrdersIZSeedOmrCreditApplications :exec
INSERT INTO orders.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, applied_on,
        created_at, created_by_membership_id)
SELECT md5(sqlc.arg(seed)::text || 'ca' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid, 'receipt',
       md5(sqlc.arg(seed)::text || 'r' || g)::uuid, 'invoice', md5(sqlc.arg(seed)::text || 'inv' || (g % 30000))::uuid, 100, current_date - (g % 30),
       now() - (g || ' minutes')::interval, gen_random_uuid()
FROM generate_series(0, 59999) g;

-- name: OrdersIZSeedOmrCheques :exec
INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name, amount_paise, cheque_date,
        received_on, state, deposited_on, cleared_on, created_by_membership_id, recorded_at, updated_at)
SELECT md5(sqlc.arg(seed)::text || 'chq' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid, '123456', 'Bank', 'bank' || g,
       'Drawer', 100, current_date, current_date, (ARRAY['in_hand', 'deposited', 'cleared'])[1 + g % 3],
       CASE WHEN g % 3 > 0 THEN current_date END, CASE WHEN g % 3 = 2 THEN current_date END, gen_random_uuid(), now(), now()
FROM generate_series(0, 29999) g;

-- name: OrdersIZSeedOmrChequeAllocations :exec
INSERT INTO orders.cheque_allocations (tenant_id, cheque_id, order_id, amount_paise, created_by_membership_id)
SELECT md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'chq' || g)::uuid, md5(sqlc.arg(seed)::text || 'ord' || g)::uuid, 100, gen_random_uuid()
FROM generate_series(0, 29999) g;

-- name: OrdersIZSeedOmrReceiptOrderEffects :exec
INSERT INTO orders.receipt_order_effects (tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at, created_by_membership_id)
SELECT md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'r' || g)::uuid, md5(sqlc.arg(seed)::text || 'ord' || (g % 30000))::uuid,
       CASE WHEN g % 10 = 0 THEN 'failed' ELSE 'applied' END, CASE WHEN g % 10 = 0 THEN 'order_moved_on' ELSE '' END, 'invoiced', now(),
       gen_random_uuid()
FROM generate_series(0, 89999, 5) g;

-- name: OrdersIZSeedScopeReceipts :exec
-- 100,000 receipts of 5,000 customers (md5('scope' || k), 20 each).
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
        earmark, earmark_reason, created_at, created_by_membership_id)
SELECT '{}', '{}', gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, 9000 + g, md5('scope' || (g % 5000))::uuid, 100 + (g * 37) % 700, 'upi', current_date - (g % 400), 100 + (g * 37) % 700,
       'none', '', now() - (g || ' seconds')::interval, gen_random_uuid()
FROM generate_series(0, 99999) g;

-- name: OrdersIZSeedScopeAccounts :exec
INSERT INTO orders.customer_accounts (tenant_id, customer_lead_id, hold, hold_reason, version, created_by_membership_id,
        updated_by_membership_id, updated_at)
SELECT sqlc.arg(tenant_id)::text::uuid, md5('scope' || k)::uuid, 'auto', '', 1, gen_random_uuid(), gen_random_uuid(), now() FROM generate_series(0, 4999) k;

-- name: OrdersIZSeedSkewReceipts :exec
-- 3,000 receipts of one customer and 7,363 of 199 others.
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
        earmark, earmark_reason, created_at, created_by_membership_id)
SELECT '{}', '{}', gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, 50000 + g, md5('skew' || CASE WHEN g < 3000 THEN 0 ELSE 1 + (g - 3000) % 199 END)::uuid, 100 + (g * 37) % 900,
       CASE WHEN g % 4 = 0 THEN 'cash' ELSE 'upi' END, current_date - (g % 300), 100 + (g * 37) % 900, 'none', '', now() - (g || ' seconds')::interval, gen_random_uuid()
FROM generate_series(0, 10362) g;

-- name: OrdersIZSeedResidualReceipts :exec
-- 20 customers of 60 receipts each, every third a cash one.
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
        earmark, earmark_reason, created_at, created_by_membership_id)
SELECT '{}', '{}', gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, 20000 + g, md5('res' || (g % 20))::uuid, 100 + (g * 37) % 90, CASE WHEN g % 3 = 0 THEN 'cash' ELSE 'upi' END,
       current_date - (g % 25), 100 + (g * 37) % 90, 'none', '', now() - (g || ' minutes')::interval, gen_random_uuid()
FROM generate_series(0, 1199) g;

-- name: OrdersIZSeedWideReceipts :exec
-- 1,200 receipts of 300 customers (ties in the sort keys on purpose).
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
        earmark, earmark_reason, created_at, created_by_membership_id)
SELECT '{}', '{}', gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, 5000 + g, md5('wide' || (g % 300))::uuid, 100 + (g * 37) % 700, 'upi', current_date - (g % 40), 100 + (g * 37) % 700,
       'none', '', now() - (g || ' minutes')::interval, gen_random_uuid()
FROM generate_series(0, 1199) g;

-- name: OrdersIZReadReceiptsOfCustomers :many
SELECT id::text AS id, customer_lead_id::text AS customer_lead_id, amount_paise, received_on::text AS received_on FROM orders.receipts
WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND customer_lead_id = ANY(sqlc.arg(customers)::text[]::uuid[]);

-- name: OrdersIZReadCashReceiptsOfCustomers :many
SELECT id::text AS id, customer_lead_id::text AS customer_lead_id, amount_paise, received_on::text AS received_on FROM orders.receipts
WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND method = 'cash' AND customer_lead_id = ANY(sqlc.arg(customers)::text[]::uuid[]);

-- name: OrdersIZSeedSearchScopeReceipts :exec
-- numbers 1000 to 2999; receipts 1000, 1001, 1002 are the scoped customer's: 1000 and 1001 are cash, 1002 is upi and cancelled,
-- 1001 is earmarked to the order, 1000 is received on 2026-11-02, the rest of its three and the others on 2026-12-01
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
        order_id, earmark, earmark_reason, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
SELECT '{}', '{}', gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, g, CASE WHEN g IN (1000, 1001, 1002) THEN sqlc.arg(scoped)::text::uuid ELSE sqlc.arg(other)::text::uuid END, 500,
       CASE WHEN g IN (1000, 1001) THEN 'cash' ELSE 'upi' END,
       CASE WHEN g = 1000 THEN date '2026-11-02' ELSE date '2026-12-01' END, 500,
       CASE WHEN g IN (1001, 1500) THEN sqlc.arg(order_id)::text::uuid END, CASE WHEN g IN (1001, 1500) THEN 'pending' ELSE 'none' END, '',
       now() - (g || ' minutes')::interval, gen_random_uuid(),
       CASE WHEN g IN (1002, 1700) THEN now() END, CASE WHEN g IN (1002, 1700) THEN 'entered twice' ELSE '' END,
       CASE WHEN g IN (1002, 1700) THEN gen_random_uuid() END
FROM generate_series(1000, 2999) g;

-- name: OrdersIZSeedBroadPrefixReceipts :exec
-- 6,000 receipts RCT-10000000 .. and one RCT-1000, the oldest.
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
        earmark, earmark_reason, created_at, created_by_membership_id)
SELECT '{}', '{}', gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, CASE WHEN g = 0 THEN 1000 ELSE 10000000 + g - 1 END, sqlc.arg(customer_lead_id)::text::uuid, 500, 'upi', current_date - (6000 - g) / 20, 500,
       'none', '', now() - ((6000 - g) || ' minutes')::interval, gen_random_uuid()
FROM generate_series(0, 6000) g;

-- name: OrdersIZReceiptIDByNumberSeq :one
SELECT id::text AS id FROM orders.receipts WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND number_seq = sqlc.arg(number_seq)::bigint;

-- name: OrdersIZSeedEarmarkedReceipts :exec
-- receipt g of company g % 5: a third with no order; the rest each the one token of its own order (md5(seed || 'o' || g)),
-- pending, held or released by the order's cancel by turns
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on,
		on_account_paise, order_id, earmark, earmark_reason, created_at, created_by_membership_id)
SELECT '{}', '{}', md5(sqlc.arg(seed)::text || 'r' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, g + 1, md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid, 100, 'upi',
       current_date - (g % 300), 100,
       CASE WHEN g % 3 = 0 THEN NULL ELSE md5(sqlc.arg(seed)::text || 'o' || g)::uuid END,
       CASE WHEN g % 3 = 0 THEN 'none' ELSE (ARRAY['pending', 'held', 'released'])[1 + (g / 3) % 3] END,
       CASE WHEN g % 3 <> 0 AND (g / 3) % 3 = 2 THEN 'order_cancelled' ELSE '' END,
       now() - (g || ' minutes')::interval, gen_random_uuid()
FROM generate_series(0, 29999) g;

-- name: OrdersIZSeedSnapshotReceipts :exec
-- Five unapplied receipts, as the schema owner (foreign keys off: the snapshot, not the order graph, is under test).
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
        earmark, earmark_reason, created_at, created_by_membership_id)
SELECT '{}', '{}', gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, 7000 + g, gen_random_uuid(), 500, 'upi', current_date - g, 500,
       'none', '', now() - (g || ' minutes')::interval, gen_random_uuid()
FROM generate_series(0, 4) g;

-- name: OrdersIZCancelReceiptsOfTenant :exec
UPDATE orders.receipts SET cancelled_at = now(), cancel_reason = 'entered twice', cancelled_by_membership_id = gen_random_uuid() WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid;

-- name: OrdersIZSeedPlanGateInvoiceReceivables :exec
-- `n` invoice receivables over `companies` companies md5(seed || g) and 4,000 customers, a third paid.
INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
		billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
SELECT md5(sqlc.arg(seed)::text || (g % sqlc.arg(companies)::int))::uuid, gen_random_uuid(), gen_random_uuid(), md5('cl' || (g % 4000))::uuid, 'INV/' || g, now(),
       1000, CASE WHEN g % 3 = 0 THEN 1000 ELSE 0 END, 0, CASE WHEN g % 3 = 0 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + ((g % 400) - 300)
FROM generate_series(1, sqlc.arg(n)::int) g;

-- name: OrdersIZSeedScanOpeningReceivables :exec
-- The opening receivables of the old books: one in ten an opening credit, one in ten paid.
INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at,
		billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
SELECT md5(sqlc.arg(seed)::text || (g % sqlc.arg(companies)::int))::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid, 'OLD-' || g, now(),
       CASE WHEN g % 10 = 0 THEN -300 ELSE 1000 END, CASE WHEN g % 10 = 5 THEN 1000 ELSE 0 END, 0,
       CASE WHEN g % 10 = 0 THEN -300 WHEN g % 10 = 5 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + ((g % 400) - 300)
FROM generate_series(1, 25000) g;

-- name: OrdersIZSeedStoreOpeningReceivables :exec
-- 300,000 opening receivables, one in five without a number (lane OA), one in ten an opening credit, one in ten paid.
INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at,
		billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
SELECT md5(sqlc.arg(seed)::text || (g % sqlc.arg(companies)::int))::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid, CASE WHEN (g / 60) % 5 = 2 THEN '' ELSE 'OLD-' || g END, now(),
       CASE WHEN g % 10 = 0 THEN -300 ELSE 1000 END, CASE WHEN g % 10 = 5 THEN 1000 ELSE 0 END, 0,
       CASE WHEN g % 10 = 0 THEN -300 WHEN g % 10 = 5 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + ((g % 400) - 300)
FROM generate_series(1, 300000) g;

-- name: OrdersIZSeedOpeningEntries :exec
-- The opening entry of every opening receivable a plan gate seeded for the companies md5(seed || g), g in [0, companies): the
-- projection never holds an opening row without its entry. An opening credit is an advance on account (no terms), the first
-- numberless row of a customer is its ledger difference, the rest are bills of 30 days.
INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on,
		terms_days, open_paise, import_id, created_at, created_by_membership_id)
SELECT r.opening_receivable_id, r.tenant_id, r.customer_lead_id,
       CASE WHEN r.billed_paise < 0 THEN 'on_account'
            WHEN r.invoice_number = '' AND row_number() OVER (PARTITION BY r.tenant_id, r.customer_lead_id
                                                              ORDER BY r.invoice_number, r.due_on, r.document_id) = 1 THEN 'difference'
            ELSE 'bill' END,
       r.invoice_number, r.due_on - CASE WHEN r.billed_paise < 0 THEN 0 ELSE 30 END, r.due_on,
       CASE WHEN r.billed_paise < 0 THEN 0 ELSE 30 END, r.billed_paise, gen_random_uuid(), now(), gen_random_uuid()
FROM   orders.receivables r
WHERE  r.tenant_id IN (SELECT md5(sqlc.arg(seed)::text || g)::uuid FROM generate_series(0, sqlc.arg(companies)::int - 1) g)
AND    r.opening_receivable_id IS NOT NULL;
