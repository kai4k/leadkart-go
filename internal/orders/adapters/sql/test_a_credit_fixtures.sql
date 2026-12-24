-- Fixtures for the credit-read plan gate (credit_applications_integration_test.go): bulk company data as the schema owner.
-- Test-only: called from adapters/adapterstest. Not shipped statements.

-- name: FixtureACreditInvoices :exec
INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq, number_display, subtotal_paise, tax_paise,
		        grand_total_paise, issued_at, issued_by_membership_id, terms_days, due_on, company_state_code, place_of_supply, round_off_rule, customer_lead_id, buyer_name, seller_gstin, buyer, seller, payment_details, terms)
		   SELECT md5(sqlc.arg(seed)::text || 'inv' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'ord' || g)::uuid, 'invoice', '2026-27', g + 1,
		          'INV/' || g, 1000, 0, 1000, now() - (g || ' minutes')::interval, gen_random_uuid(), 30, current_date + 30, '29', '29', false, md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid, 'Buyer', '29ABCDE1234F1Z5', '{}', '{}', '{}', '{}'
		   FROM generate_series(0, 29999) g;

-- name: FixtureACreditOrders :exec
INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise,
		        grand_total_paise, number_seq, invoice_id, confirmed_at, packed_at, invoiced_at, created_at, created_by_membership_id,
		        seller_membership_id, company_state_code, place_of_supply, round_off_rule)
		   SELECT md5(sqlc.arg(seed)::text || 'ord' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, gen_random_uuid(), md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid,
		          'invoiced', '[]'::jsonb, 1000, 0, 1000, g + 1, md5(sqlc.arg(seed)::text || 'inv' || g)::uuid, now() - interval '3 days',
		          now() - interval '2 days', now() - interval '1 day', now() - interval '4 days', gen_random_uuid(), gen_random_uuid(), '29', '29', false
		   FROM generate_series(0, 29999) g;

-- name: FixtureACreditInvoiceReceivables :exec
INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
		        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		   SELECT md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'inv' || g)::uuid, md5(sqlc.arg(seed)::text || 'ord' || g)::uuid,
		          md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid, 'INV/' || g, now(), 1000, 0, 0, 1000, now(), gen_random_uuid(), current_date + 30
		   FROM generate_series(0, 29999) g;

-- name: FixtureACreditOpeningReceivables :exec
INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days, open_paise, import_id,
		        created_at, created_by_membership_id)
		   SELECT md5(sqlc.arg(seed)::text || 'op' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid,
		          CASE WHEN g % 10 = 1 THEN 'on_account' ELSE 'bill' END, 'OLD-' || g, current_date - 400 + (g % 90),
		          current_date - 400 + (g % 90) + CASE WHEN g % 10 = 1 THEN 0 ELSE 30 END, CASE WHEN g % 10 = 1 THEN 0 ELSE 30 END,
		          CASE WHEN g % 10 = 1 THEN -300 ELSE 1000 END, gen_random_uuid(), now(), gen_random_uuid()
		   FROM generate_series(0, 29999) g;

-- name: FixtureACreditOpeningReceivableReceivables :exec
INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
		        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		   SELECT md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'op' || g)::uuid, md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid, 'OLD-' || g, now(),
		          CASE WHEN g % 10 = 1 THEN -300 ELSE 1000 END, 0, 0, CASE WHEN g % 10 = 1 THEN -300 ELSE 1000 END, now(), gen_random_uuid(),
		          current_date - 370 + (g % 90)
		   FROM generate_series(0, 29999) g;

-- name: FixtureACreditApplications :exec
INSERT INTO orders.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, applied_on,
		        created_at, created_by_membership_id)
		   SELECT md5(sqlc.arg(seed)::text || 'ca' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid,
		          (ARRAY['receipt', 'opening', 'invoice'])[1 + (g / 5) % 3],
		          md5(sqlc.arg(seed)::text || (ARRAY['r', 'op', 'inv'])[1 + (g / 5) % 3] || (g % 3000))::uuid,
		          (ARRAY['invoice', 'opening'])[1 + g % 2], md5(sqlc.arg(seed)::text || (ARRAY['inv', 'op'])[1 + g % 2] || (15000 + g % 15000))::uuid,
		          100, current_date, now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g;

-- name: FixtureACreditApplicationReversals :exec
INSERT INTO orders.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, reverses_id,
		        reason, applied_on, created_at, operator_person_id)
		   SELECT md5(sqlc.arg(seed)::text || 'rev' || a.g)::uuid, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise,
		          a.id, 'undone', current_date, a.created_at + interval '1 second', gen_random_uuid()
		   FROM (SELECT ca.*, g FROM generate_series(10, 30000, 10) g JOIN orders.credit_applications ca ON ca.id = md5(sqlc.arg(seed)::text || 'ca' || g)::uuid) a;

-- name: FixtureACreditAdvanceRefunds :exec
INSERT INTO orders.advance_refunds (id, tenant_id, number_seq, customer_lead_id, receipt_id, order_id, amount_paise, method, paid_on, created_at,
		        created_by_membership_id)
		   SELECT md5(sqlc.arg(seed)::text || 'ar' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, g, md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid,
		          md5(sqlc.arg(seed)::text || 'r' || (g % 10000))::uuid, CASE WHEN g % 5 = 0 THEN md5(sqlc.arg(seed)::text || 'ord' || (g % 6000))::uuid END, 100, 'neft',
		          current_date, now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g;

-- name: FixtureACreditAdvanceRefundReversals :exec
INSERT INTO orders.advance_refunds (id, tenant_id, customer_lead_id, receipt_id, order_id, amount_paise, method, paid_on, reverses_id, reason,
		        created_at, operator_person_id)
		   SELECT md5(sqlc.arg(seed)::text || 'arr' || a.g)::uuid, a.tenant_id, a.customer_lead_id, a.receipt_id, a.order_id, a.amount_paise, a.method, a.paid_on,
		          a.id, 'undone', a.created_at + interval '1 second', gen_random_uuid()
		   FROM (SELECT f.*, g FROM generate_series(10, 30000, 10) g JOIN orders.advance_refunds f ON f.id = md5(sqlc.arg(seed)::text || 'ar' || g)::uuid) a;

-- name: FixtureACreditPayments :exec
INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id,
		        cheque_id, cheque_presentation, customer_lead_id)
		   SELECT md5(sqlc.arg(seed)::text || 'pay' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'ord' || (g % 30000))::uuid, 'full', 'cheque', 100,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid(), md5(sqlc.arg(seed)::text || 'pchq' || g)::uuid, 1,
		          md5(sqlc.arg(seed)::text || 'c' || ((g % 30000) % 400))::uuid
		   FROM generate_series(0, 59999) g;

-- name: FixtureACreditCreditNotes :exec
INSERT INTO orders.credit_notes (id, tenant_id, invoice_id, number_kind, number_financial_year, number_seq, number_display, reason, amount_paise, taxable_value_paise, cgst_paise, sgst_paise, igst_paise, round_off_paise, lines,
		        issued_at, issued_by_membership_id)
		   SELECT md5(sqlc.arg(seed)::text || 'cn' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'inv' || g)::uuid, 'credit_note', '2026-27', g + 1,
		          'CN/' || g, 'returned', 100, 100, 0, 0, 0, 0, '[{}]'::jsonb, now(), gen_random_uuid()
		   FROM generate_series(0, 29999, 3) g;

-- name: FixtureACreditWriteOffs :exec
INSERT INTO orders.write_offs (id, tenant_id, order_id, invoice_id, number_seq, amount_paise, reason, created_by_membership_id, issued_at)
		   SELECT md5(sqlc.arg(seed)::text || 'wo' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'ord' || g)::uuid, md5(sqlc.arg(seed)::text || 'inv' || g)::uuid,
		          g + 1, 100, 'small balance written off', gen_random_uuid(), now()
		   FROM generate_series(0, 29999, 5) g;

-- name: FixtureACreditCheques :exec
INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name, amount_paise, cheque_date,
		        received_on, state, deposited_on, cleared_on, created_by_membership_id, recorded_at, updated_at)
		   SELECT md5(sqlc.arg(seed)::text || 'chq' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'c' || (g % 400))::uuid, '123456', 'Bank', 'bank' || g,
		          'Drawer', 100, current_date, current_date, (ARRAY['in_hand', 'deposited', 'cleared'])[1 + g % 3],
		          CASE WHEN g % 3 > 0 THEN current_date END, CASE WHEN g % 3 = 2 THEN current_date END, gen_random_uuid(), now(), now()
		   FROM generate_series(0, 29999) g;

-- name: FixtureACreditChequeAllocations :exec
INSERT INTO orders.cheque_allocations (tenant_id, cheque_id, order_id, amount_paise, created_by_membership_id)
		   SELECT md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'chq' || g)::uuid, md5(sqlc.arg(seed)::text || 'ord' || g)::uuid, 100, gen_random_uuid()
		   FROM generate_series(0, 29999) g;

-- name: FixtureACreditChequeReturns :exec
INSERT INTO orders.cheque_returns (id, tenant_id, cheque_id, presentation, reason, s138_eligible, memo_received_on, customer_charge_paise,
		        charged_order_id, created_by_membership_id, recorded_at)
		   SELECT md5(sqlc.arg(seed)::text || 'ret' || g)::uuid, md5(sqlc.arg(seed)::text || (g % 5))::uuid, md5(sqlc.arg(seed)::text || 'chq' || g)::uuid, 1, 'technical', false,
		          current_date, 100, md5(sqlc.arg(seed)::text || 'ord' || g)::uuid, gen_random_uuid(), now()
		   FROM generate_series(0, 29999, 3) g;

