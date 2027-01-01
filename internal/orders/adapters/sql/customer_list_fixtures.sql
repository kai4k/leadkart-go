-- Test-only fixtures of the orders adapter tests (files a-h): bulk company data for the plan gates, and the reads/writes of
-- the RLS and history proofs that no shipped statement serves. Not shipped statements: they are called only from
-- adapters/adapterstest, never from the application. Seeds run as the schema owner (foreign keys off by
-- FixtureAReplicaRole: the plan, not the document graph, is under test).

-- name: FixtureAReplicaRole :exec
SELECT set_config('session_replication_role', 'replica', false);

-- name: FixtureASetLocalTimeZone :exec
SELECT set_config('timezone', sqlc.arg('zone')::text, true);

-- name: FixtureACustomerListInvoiceReceivables :exec
INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('ca' || (g % 5))::uuid, gen_random_uuid(), gen_random_uuid(), md5('cal' || (g % 4000))::uuid, 'INV/' || g, now(),
		       1000, CASE WHEN g % 10 = 0 THEN 0 ELSE 1000 END, 0, CASE WHEN g % 10 = 0 THEN 1000 ELSE 0 END, now(), gen_random_uuid(), current_date + (g % 90)
		FROM generate_series(1, 60000) g;

-- name: FixtureACustomerListOpeningReceivables :exec
INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('ca' || (g % 5))::uuid, gen_random_uuid(), md5('cal' || (g % 4000))::uuid, 'OLD-' || g, now(),
		       CASE WHEN g % 10 = 0 THEN -300 ELSE 1000 END, CASE WHEN g % 10 = 5 THEN 1000 ELSE 0 END, 0,
		       CASE WHEN g % 10 = 0 THEN -300 WHEN g % 10 = 5 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + (g % 90) - 60
		FROM generate_series(1, 25000) g;

-- name: FixtureACustomerListReceipts :exec
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on,
			on_account_paise, order_id, earmark, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
		SELECT '{}', '{}', gen_random_uuid(), md5('ca' || (g % 5))::uuid, g, md5('cal' || (g % 4000))::uuid, 100, 'neft', current_date - (g % 300),
		       CASE WHEN g % 10 = 0 OR g % 50 = 7 OR g % 50 IN (3, 28) THEN 100 ELSE 0 END,
		       CASE WHEN g % 50 IN (3, 28) THEN gen_random_uuid() END,
		       CASE WHEN g % 50 = 3 THEN 'held' WHEN g % 50 = 28 THEN 'pending' ELSE 'none' END,
		       now() - (g || ' minutes')::interval, gen_random_uuid(),
		       CASE WHEN g % 50 = 7 THEN now() END, CASE WHEN g % 50 = 7 THEN 'keyed twice' ELSE '' END, CASE WHEN g % 50 = 7 THEN gen_random_uuid() END
		FROM generate_series(1, 30000) g;

-- name: FixtureACustomerListAccounts :exec
INSERT INTO orders.customer_accounts (tenant_id, customer_lead_id, terms_days, hold, version,
			created_by_membership_id, updated_by_membership_id, updated_at)
		SELECT md5('ca' || (g % 5))::uuid, md5('cal' || g)::uuid, 30, 'auto', 1, gen_random_uuid(), gen_random_uuid(), now()
		FROM generate_series(1, 2000) g;

-- name: FixtureAExposureInvoiceReceivables :exec
INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('ce' || (g % 5))::uuid, gen_random_uuid(), gen_random_uuid(), md5('cl' || (g % 4000))::uuid, 'INV/' || g, now(),
		       1000, CASE WHEN g % 3 = 0 THEN 1000 ELSE 0 END, 0, CASE WHEN g % 3 = 0 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + (g % 90)
		FROM generate_series(1, 60000) g;

-- name: FixtureAExposureOpeningReceivables :exec
INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('ce' || (g % 5))::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid, 'OLD-' || g, now(),
		       CASE WHEN g % 10 = 0 THEN -300 ELSE 1000 END, CASE WHEN g % 10 = 5 THEN 1000 ELSE 0 END, 0,
		       CASE WHEN g % 10 = 0 THEN -300 WHEN g % 10 = 5 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + (g % 90) - 60
		FROM generate_series(1, 25000) g;

-- name: FixtureAExposureOrders :exec
INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items,
			subtotal_paise, tax_paise, grand_total_paise, created_at, created_by_membership_id, number_seq, seller_membership_id,
			company_state_code, place_of_supply, round_off_rule)
		SELECT gen_random_uuid(), md5('ce' || (g % 5))::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid,
		       (ARRAY['complete','complete','complete','complete','confirmed','packed','cancelled'])[1 + g % 7], '[]'::jsonb,
		       1000, 0, 1000, now(), gen_random_uuid(), g, gen_random_uuid(), '29', '29', false
		FROM generate_series(1, 40000) g;

-- name: FixtureAExposureWindowOrders :exec
INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items,
			subtotal_paise, tax_paise, grand_total_paise, created_at, created_by_membership_id, number_seq, seller_membership_id,
			company_state_code, place_of_supply, round_off_rule, invoice_id)
		SELECT gen_random_uuid(), md5('ce' || (g % 5))::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid,
		       (ARRAY['invoiced','dispatching','dispatched'])[1 + g % 3], '[]'::jsonb,
		       1000, 0, 1000, now(), gen_random_uuid(), 40000 + g, gen_random_uuid(), '29', '29', false, md5('inv' || g)::uuid
		FROM generate_series(1, 30000) g;

-- name: FixtureAExposureWindowReceivables :exec
INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('ce' || (g % 5))::uuid, md5('inv' || g)::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid, 'WIN-' || g, now(),
		       1000, 0, 0, 1000, now(), gen_random_uuid(), current_date + (g % 90)
		FROM generate_series(1, 30000) g WHERE g % 2 = 0;

-- name: FixtureAExposurePayments :exec
INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id,
			cheque_id, cheque_presentation, customer_lead_id)
		SELECT gen_random_uuid(), o.tenant_id, o.id, 'full', 'cheque', o.grand_total_paise, now(), now(), gen_random_uuid(), gen_random_uuid(), 1, o.customer_lead_id
		FROM orders.orders o WHERE o.tenant_id IN (SELECT md5('ce' || g)::uuid FROM generate_series(0, 4) g) AND o.state <> 'cancelled';

-- name: FixtureAExposureReceipts :exec
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on,
			on_account_paise, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
		SELECT '{}', '{}', gen_random_uuid(), md5('ce' || (g % 5))::uuid, g, md5('cl' || (g % 4000))::uuid, 100, 'neft', current_date - (g % 300),
		       CASE WHEN g % 10 = 0 OR g % 50 = 7 THEN 100 ELSE 0 END, now() - (g || ' minutes')::interval, gen_random_uuid(),
		       CASE WHEN g % 50 = 7 THEN now() END, CASE WHEN g % 50 = 7 THEN 'keyed twice' ELSE '' END, CASE WHEN g % 50 = 7 THEN gen_random_uuid() END
		FROM generate_series(1, 30000) g;

-- name: FixtureAExposureHeldReceipts :exec
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on,
			on_account_paise, order_id, earmark, created_at, created_by_membership_id)
		SELECT '{}', '{}', gen_random_uuid(), o.tenant_id, 100000 + o.number_seq, o.customer_lead_id, 300, 'upi', current_date, 300, o.id, 'held', now(), gen_random_uuid()
		FROM orders.orders o WHERE o.tenant_id IN (SELECT md5('ce' || g)::uuid FROM generate_series(0, 4) g)
		AND o.state IN ('confirmed', 'packed') AND o.number_seq % 2 = 0;

-- name: FixtureAHomeChequesCheques :exec
INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name,
			amount_paise, cheque_date, received_on, state, presentations, created_by_membership_id, recorded_at, updated_at)
		SELECT md5('hcc' || g)::uuid, md5('hc' || (g % 5))::uuid, md5('hl' || (g % 5) || '-' || ((g / 5) / 5))::uuid, lpad((g % 999999)::text, 6, '0'), 'HDFC Bank', 'hdfc bank', 'Drawer',
		       100000 + g, current_date + ((g % 40) - 20),
		       current_date - 30,
		       (ARRAY['cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared',
		              'cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared','cleared',
		              'in_hand','in_hand','deposited','bounced','returned'])[1 + (g / 5) % 25],
		       1, gen_random_uuid(), now(), now()
		FROM generate_series(1, 100000) g;

-- name: FixtureAHomeChequesReturns :exec
INSERT INTO orders.cheque_returns (id, tenant_id, cheque_id, presentation, reason, s138_eligible, memo_received_on, created_by_membership_id, recorded_at)
		SELECT gen_random_uuid(), tenant_id, id, 1, 'insufficient_funds', true, current_date - 10, gen_random_uuid(), now()
		FROM orders.cheques WHERE state = 'bounced' AND tenant_id IN (SELECT md5('hc' || g)::uuid FROM generate_series(0, 4) g);

-- name: FixtureAHomeOrders :exec
INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise, grand_total_paise, number_seq,
		                            confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at, completed_at, cancelled_at, cancel_prior_state, cancelled_by_membership_id, cancel_requested_at, created_at, created_by_membership_id, seller_membership_id,
		                            company_state_code, place_of_supply, round_off_rule)
		 SELECT gen_random_uuid(), c.id, gen_random_uuid(), md5('gl' || (g % 1000))::uuid, s.state,
		        jsonb_build_array(jsonb_build_object('product_id', md5('gp' || (g % 300)), 'sku', 'S', 'description', 'd', 'quantity', 10, 'unit_mrp_paise', 1000, 'unit_sale_paise', 900, 'gst_rate_bps', 500, 'hsn', '30049099')),
		        (40000 + (g % 20) * 1000), 0, (40000 + (g % 20) * 1000), g,
		        CASE WHEN s.rank >= 3 THEN a.at + interval '1 hour' END, CASE WHEN s.rank >= 4 THEN a.at + interval '2 hours' END,
		        CASE WHEN s.rank >= 5 THEN a.at + interval '3 hours' END, CASE WHEN s.rank >= 6 THEN a.at + interval '1 day' END,
		        CASE WHEN s.rank >= 7 THEN a.at + interval '2 days' END, CASE WHEN s.rank >= 8 THEN a.at + interval '3 days' END,
		        CASE WHEN s.state = 'cancelled' THEN a.at + interval '1 hour' END, CASE WHEN s.state = 'cancelled' THEN 'quotation_approved' END,
		        CASE WHEN s.state = 'cancelled' THEN md5('gm')::uuid END, CASE WHEN s.state = 'cancelled' THEN a.at + interval '1 hour' END, a.at, md5('gm')::uuid, md5('gs' || (g % 30))::uuid,
		        '29', '29', false
		 FROM (SELECT sqlc.arg(tenant_id)::uuid AS id, sqlc.arg(orders_per_company)::int AS n UNION ALL SELECT md5('go' || k)::uuid, 300 FROM generate_series(1, 20) k) c
		 CROSS JOIN LATERAL generate_series(1, c.n) g
		 CROSS JOIN LATERAL (SELECT timestamptz '2026-01-01' + g * interval '40 minutes' AS at) a
		 CROSS JOIN LATERAL (SELECT CASE
		        WHEN g % 100 < 82 THEN 'complete'  WHEN g % 100 < 88 THEN 'cancelled' WHEN g % 100 < 91 THEN 'quotation_approved'
		        WHEN g % 100 < 93 THEN 'token_paid' WHEN g % 100 < 95 THEN 'confirmed' WHEN g % 100 < 97 THEN 'packed'
		        WHEN g % 100 < 98 THEN 'invoiced' ELSE 'dispatched' END AS state) st
		 CROSS JOIN LATERAL (SELECT st.state, CASE st.state WHEN 'quotation_approved' THEN 1 WHEN 'token_paid' THEN 2 WHEN 'confirmed' THEN 3
		        WHEN 'packed' THEN 4 WHEN 'invoiced' THEN 5 WHEN 'dispatched' THEN 6 WHEN 'complete' THEN 8 ELSE 0 END AS rank) s;

-- name: FixtureAHomeInvoices :exec
INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq, number_display, subtotal_paise, tax_paise, grand_total_paise, issued_at, issued_by_membership_id, terms_days, due_on,
		                              company_state_code, place_of_supply, round_off_rule, customer_lead_id, buyer_name, seller_gstin, buyer, seller, payment_details, terms)
		 SELECT gen_random_uuid(), o.tenant_id, o.id, 'invoice', '2025-26', o.number_seq, 'INV/' || o.number_seq, o.grand_total_paise, 0, o.grand_total_paise, o.invoiced_at, md5('gm')::uuid, 30, o.invoiced_at::date + 30,
		        '29', '29', false, o.customer_lead_id, 'Buyer', '29ABCDE1234F1Z5', '{}', '{}', '{}', '{}'
		 FROM orders.orders o WHERE (o.tenant_id = sqlc.arg(tenant_id)::uuid OR o.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k))
		   AND o.state IN ('complete', 'invoiced', 'dispatched');

-- name: FixtureAHomeSalesLedger :exec
INSERT INTO orders.sales_ledger (tenant_id, source_id, line_no, kind, seller_membership_id, customer_lead_id, product_id, occurred_at, paise, quantity, created_by_membership_id)
		 SELECT i.tenant_id, i.id, 0, 'invoice', o.seller_membership_id, o.customer_lead_id, md5('gp' || (o.number_seq % 300))::uuid, i.issued_at, o.subtotal_paise, 10, md5('gm')::uuid
		 FROM orders.invoices i JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
		 WHERE i.tenant_id = sqlc.arg(tenant_id)::uuid OR i.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k);

-- name: FixtureAHomePayments :exec
INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id,
		        cheque_id, cheque_presentation, customer_lead_id)
		 SELECT gen_random_uuid(), o.tenant_id, o.id, 'full', 'cheque', o.grand_total_paise, o.completed_at, o.completed_at, md5('gm')::uuid,
		        gen_random_uuid(), 1, o.customer_lead_id
		 FROM orders.orders o WHERE (o.tenant_id = sqlc.arg(tenant_id)::uuid OR o.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k))
		   AND o.state = 'complete' AND o.number_seq % 7 <> 0;

-- name: FixtureAHomeReceipts :exec
INSERT INTO orders.receipts (seller, buyer, id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
		                              created_at, created_by_membership_id)
		 SELECT '{}', '{}', gen_random_uuid(), o.tenant_id, o.number_seq, o.customer_lead_id, o.grand_total_paise, 'neft',
		        (o.completed_at AT TIME ZONE 'UTC' + interval '5 hours 30 minutes')::date, CASE WHEN o.number_seq % 5 = 0 THEN 100 ELSE 0 END,
		        o.completed_at, md5('gm')::uuid
		 FROM orders.orders o WHERE (o.tenant_id = sqlc.arg(tenant_id)::uuid OR o.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k))
		   AND o.state = 'complete';

-- name: FixtureAHomeInvoiceReceivables :exec
INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise, credited_paise, outstanding_paise, created_by_membership_id, due_on)
		 SELECT i.tenant_id, i.id, i.order_id, o.customer_lead_id, i.number_display, i.issued_at, i.grand_total_paise,
		        COALESCE(p.amount_paise, 0), 0, i.grand_total_paise - COALESCE(p.amount_paise, 0), md5('gm')::uuid, i.due_on
		 FROM orders.invoices i JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
		 LEFT JOIN orders.payments p ON p.tenant_id = i.tenant_id AND p.order_id = i.order_id
		 WHERE i.tenant_id = sqlc.arg(tenant_id)::uuid OR i.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k);

-- name: FixtureAHomeOpeningReceivables :exec
INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise, credited_paise, outstanding_paise, created_by_membership_id, due_on)
		 SELECT c.id, gen_random_uuid(), md5('gl' || (g % 1000))::uuid, 'OLD-' || g, timestamptz '2025-12-01',
		        CASE WHEN g % 10 = 0 THEN -300 ELSE 1000 END, CASE WHEN g % 10 = 5 THEN 1000 ELSE 0 END, 0,
		        CASE WHEN g % 10 = 0 THEN -300 WHEN g % 10 = 5 THEN 0 ELSE 1000 END, md5('gm')::uuid, date '2025-09-01' + (g % 150)
		 FROM (SELECT sqlc.arg(tenant_id)::uuid AS id, 5000 AS n UNION ALL SELECT md5('go' || k)::uuid, 300 FROM generate_series(1, 20) k) c
		 CROSS JOIN LATERAL generate_series(1, c.n) g;

-- name: FixtureAHomeTargetPlans :exec
INSERT INTO orders.target_plans (tenant_id, id, membership_id, period, value_paise, version, updated_by, updated_at, created_by_membership_id)
		 SELECT c.id, md5(c.id::text || 'tp' || m || '-' || p)::uuid, md5('gs' || m)::uuid,
		        to_char(date '2025-10-01' + p * interval '1 month', 'YYYY-MM'), CASE WHEN m % 2 = 0 THEN 500000 END, 1, md5('gm')::uuid, now(), md5('gm')::uuid
		 FROM (SELECT sqlc.arg(tenant_id)::uuid AS id UNION ALL SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k) c
		 CROSS JOIN generate_series(0, 29) m CROSS JOIN generate_series(0, 11) p;

-- name: FixtureAHomeTargetPlanLines :exec
INSERT INTO orders.target_plan_lines (tenant_id, plan_id, product_id, quantity, created_by_membership_id)
		 SELECT tp.tenant_id, tp.id, md5('gp' || j)::uuid, 10, md5('gm')::uuid
		 FROM orders.target_plans tp CROSS JOIN generate_series(0, 2) j
		 WHERE (tp.tenant_id = sqlc.arg(tenant_id)::uuid OR tp.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k)) AND tp.value_paise IS NULL;

-- name: FixtureACreditToApplyBody :one
-- The body of the SQL function the credit reads call: a function with sub-selects is never inlined, so the plan gates plan it as text.
SELECT prosrc::text AS body FROM pg_catalog.pg_proc WHERE oid = 'orders.customer_credit_to_apply_paise(uuid, uuid)'::regprocedure;

-- name: FixtureACustomerHistoryCount :one
SELECT count(*) FROM orders.customer_account_history
WHERE  tenant_id = sqlc.arg('tenant_id') AND customer_lead_id = sqlc.arg('customer_lead_id');

-- name: FixtureACustomerHistoryImportCounts :one
SELECT count(*) FILTER (WHERE reason = 'Imported' AND version = 1) AS imported,
       count(*) FILTER (WHERE operator_person_id = sqlc.arg('operator_person_id') AND created_by_membership_id IS NULL) AS by_operator,
       count(*) AS total
FROM   orders.customer_account_history
WHERE  tenant_id = sqlc.arg('tenant_id');

-- name: FixtureABatchAllocationRows :many
-- The order's rows as "request:current|superseded" (the writer keeps them; no shipped query serves them).
SELECT (reservation_request_id::text || ':' || CASE WHEN superseded_at IS NULL THEN 'current' ELSE 'superseded' END)::text AS row_state
FROM   orders.order_batch_allocations
WHERE  order_id = sqlc.arg('order_id')
ORDER  BY 1;

-- name: FixtureABatchAllocationDelete :exec
-- The application role holds no DELETE on the table: the proof is the refusal.
DELETE FROM orders.order_batch_allocations WHERE order_id = sqlc.arg('order_id');

-- name: FixtureABatchAllocationsSeed :exec
INSERT INTO orders.order_batch_allocations (tenant_id, reservation_request_id, order_id, product_id, batch_id,
        quantity, batch_number, manufacturer_name, expiry_month, mrp_paise, reserved_at, created_by_membership_id)
SELECT md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'r' || (g / 15))::uuid, md5(sqlc.arg(seed)::text || 'o' || (g / 15))::uuid,
       md5(sqlc.arg(seed)::text || 'p' || g)::uuid, md5(sqlc.arg(seed)::text || 'b' || g)::uuid, 1, 'B', 'Acme', '2027-05', 100, now(),
       md5(sqlc.arg(seed)::text || 'm')::uuid
FROM   generate_series(0, 29999) g;

-- name: FixtureADispatchRequestCount :one
-- No WHERE clause: what the tenant's scope shows of the table.
SELECT count(*) FROM orders.dispatch_requests;

-- name: FixtureADispatchRequestTouch :execrows
-- No tenant predicate: whether the row policy alone hides another company's row.
UPDATE orders.dispatch_requests SET updated_at = now() WHERE id = sqlc.arg('id');

-- name: FixtureADispatchRequestDelete :execrows
-- No tenant predicate and no delete policy: the rows are never deleted.
DELETE FROM orders.dispatch_requests WHERE id = sqlc.arg('id');

-- name: FixtureADepositSlipsSeed :exec
-- 100,000 slips over five companies; split_accounts gives each company three bank accounts, else every slip its own.
INSERT INTO orders.deposit_slips (id, tenant_id, number_seq, bank_account_id, bank_label, state, deposit_on, created_by_membership_id, created_at, updated_at)
SELECT md5('ds-s' || g)::uuid, md5('ds' || (g % 5))::uuid, g,
       CASE WHEN sqlc.arg(split_accounts)::boolean THEN md5('ds-a' || (g % 5) || '-' || (g / 5 % 3))::uuid ELSE gen_random_uuid() END,
       'HDFC', 'draft', NULL, gen_random_uuid(), now() - (g || ' minutes')::interval, now()
FROM   generate_series(1, 100000) g;

-- name: FixtureADepositSlipChequesSeed :exec
INSERT INTO orders.deposit_slip_cheques (tenant_id, slip_id, cheque_id, amount_paise, draft, created_by_membership_id)
SELECT md5('ds' || (g % 5))::uuid, md5('ds-s' || g)::uuid, md5('ds-c' || g || '-' || k)::uuid, 35000, true, gen_random_uuid()
FROM   generate_series(1, 100000) g CROSS JOIN generate_series(1, 3) k;

-- name: FixtureAHomeStaleCheque :exec
-- A cheque still in hand dated 200 days ago: it can only be handed back, so it is never "to deposit".
INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name,
        amount_paise, cheque_date, received_on, state, presentations, created_by_membership_id, recorded_at, updated_at)
VALUES (gen_random_uuid(), sqlc.arg('tenant_id'), gen_random_uuid(), '999999', 'Stale Bank', 'stale bank', 'Drawer', 777, current_date - 200, current_date - 200,
        'in_hand', 1, gen_random_uuid(), now(), now());

-- name: FixtureAHomeLapsedAndSettledBounces :exec
-- A bounce whose 30 notice days ran out 10 days ago, and a settled one: neither is "notice due".
WITH c AS (
    INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name,
            amount_paise, cheque_date, received_on, state, presentations, created_by_membership_id, recorded_at, updated_at)
    VALUES (gen_random_uuid(), sqlc.arg('tenant_id'), gen_random_uuid(), '999998', 'Lapsed Bank', 'lapsed bank', 'Drawer', 888, current_date - 45, current_date - 45,
            'bounced', 1, gen_random_uuid(), now(), now()),
           (gen_random_uuid(), sqlc.arg('tenant_id'), gen_random_uuid(), '999997', 'Settled Bank', 'settled bank', 'Drawer', 999, current_date - 12, current_date - 12,
            'settled', 1, gen_random_uuid(), now(), now())
    RETURNING id, tenant_id, cheque_date)
INSERT INTO orders.cheque_returns (id, tenant_id, cheque_id, presentation, reason, s138_eligible, memo_received_on, settled_on, created_by_membership_id, recorded_at)
SELECT gen_random_uuid(), tenant_id, id, 1, 'insufficient_funds', true, cheque_date + 5,
       CASE WHEN cheque_date = current_date - 12 THEN current_date ELSE NULL END, gen_random_uuid(), now() FROM c;

-- name: FixtureAHomeChequeCounts :one
SELECT count(*) FILTER (WHERE state = 'in_hand' AND cheque_date <= current_date AND cheque_date >= sqlc.arg('fresh_from')::date) AS in_hand_due,
       count(*) FILTER (WHERE state = 'deposited') AS deposited,
       count(*) FILTER (WHERE state = 'bounced') AS bounced
FROM   orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id');

-- name: FixtureAHomeLatestBouncedNumber :one
SELECT cheque_number FROM orders.cheques
WHERE  tenant_id = sqlc.arg('tenant_id') AND state = 'bounced'
ORDER  BY cheque_date DESC, id DESC LIMIT 1;

-- name: FixtureAHomeNewestOrderIDs :many
SELECT id::text AS id FROM orders.orders WHERE tenant_id = sqlc.arg('tenant_id') ORDER BY created_at DESC LIMIT 8;
