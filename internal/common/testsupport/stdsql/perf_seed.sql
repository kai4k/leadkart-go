-- Bulk seed of a realistic company for the Home latency test (internal/home/ports/home_perf_integration_test.go): tens of thousands of
-- rows set-based under the company's tenant. Run in one tenant transaction, in the order below. Test support only.

-- name: SeedPerfLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, city, district, created_at)
		   SELECT gen_random_uuid(), sqlc.arg(tenant_id)::uuid, 'interested', 'warm', 'Customer ' || g, '+91' || (9000000000 + g)::text, 'Pune', 'Aundh', timestamptz '2025-05-01'
		   FROM generate_series(1, 2000) g;

-- name: SeedPerfProducts :exec
INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, reorder_level, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), sqlc.arg(tenant_id)::uuid, 'SKU-' || g, 'Product ' || g, 'Tablet', '10', '3004', 500, CASE WHEN g % 10 = 0 THEN 500 ELSE 0 END, timestamptz '2025-05-01', timestamptz '2025-05-01', gen_random_uuid()
		   FROM generate_series(1, 300) g;

-- name: SeedPerfBatches :exec
WITH perf_products AS (SELECT id, row_number() OVER (ORDER BY id) AS rn FROM inventory.products WHERE tenant_id = sqlc.arg(tenant_id)::uuid)
INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date, manufacturer_name,
		                                manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_quarantined, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), p.id, sqlc.arg(tenant_id)::uuid, 'B' || p.rn || '-' || k, date '2025-01-01',
		          (date_trunc('month', current_date +((p.rn * k * 17) % 900 - 100) * interval '1 day') + interval '1 month - 1 day')::date,
		          'Acme', 'ML-1', 1000, 500, CASE WHEN (p.rn + k) % 4 = 0 THEN 0 ELSE 50 END, CASE WHEN (p.rn + k) % 60 = 0 AND (p.rn + k) % 4 <> 0 THEN 10 ELSE 0 END,
		          timestamptz '2025-05-01', timestamptz '2025-05-01', gen_random_uuid()
		   FROM perf_products p CROSS JOIN generate_series(1, 5) k;

-- name: SeedPerfOrders :exec
WITH perf_leads AS (SELECT id, row_number() OVER (ORDER BY id) AS rn FROM crm.crm_leads WHERE tenant_id = sqlc.arg(tenant_id)::uuid), perf_products AS (SELECT id, row_number() OVER (ORDER BY id) AS rn FROM inventory.products WHERE tenant_id = sqlc.arg(tenant_id)::uuid)
INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise, grand_total_paise, number_seq,
		                                confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at, completed_at, cancelled_at, cancel_prior_state, cancelled_by_membership_id, cancel_requested_at, created_at, created_by_membership_id, seller_membership_id,
		                                company_state_code, place_of_supply, round_off_rule)
		     SELECT gen_random_uuid(), sqlc.arg(tenant_id)::uuid, gen_random_uuid(), l.id, s.state,
		            (SELECT jsonb_agg(jsonb_build_object('product_id', pr.id, 'sku', 'S', 'description', 'd', 'quantity', 10, 'unit_mrp_paise', 1000, 'unit_sale_paise', 900, 'gst_rate_bps', 500, 'hsn', '3004'))
		               FROM generate_series(1, 5) k JOIN perf_products pr ON pr.rn = 1 + ((g * k) % 300)),
		            (40000 + (g % 20) * 1000), 0, (40000 + (g % 20) * 1000), g,
		            CASE WHEN s.rank >= 3 THEN c.at + interval '1 hour' END, CASE WHEN s.rank >= 4 THEN c.at + interval '2 hours' END,
		            CASE WHEN s.rank >= 5 THEN c.at + interval '3 hours' END, CASE WHEN s.rank >= 6 THEN c.at + interval '1 day' END,
		            CASE WHEN s.rank >= 7 THEN c.at + interval '2 days' END, CASE WHEN s.rank >= 8 THEN c.at + interval '3 days' END,
		            CASE WHEN s.state = 'cancelled' THEN c.at + interval '1 hour' END, CASE WHEN s.state = 'cancelled' THEN 'quotation_approved' END,
		            CASE WHEN s.state = 'cancelled' THEN sqlc.arg(membership_id)::uuid END, CASE WHEN s.state = 'cancelled' THEN c.at + interval '1 hour' END, c.at, sqlc.arg(membership_id)::uuid, sqlc.arg(membership_id)::uuid, '29', '29', false
		     FROM generate_series(1, 20000) g
		     CROSS JOIN LATERAL (SELECT now() - (20000 - g) * interval '21 minutes' AS at) c
		     CROSS JOIN LATERAL (SELECT CASE
		            WHEN g % 1000 < 940 THEN 'complete'  WHEN g % 1000 < 960 THEN 'cancelled' WHEN g % 1000 < 975 THEN 'quotation_approved'
		            WHEN g % 1000 < 980 THEN 'token_paid' WHEN g % 1000 < 985 THEN 'confirmed' WHEN g % 1000 < 990 THEN 'packed'
		            WHEN g % 1000 < 995 THEN 'invoiced' ELSE 'dispatched' END AS state) st
		     CROSS JOIN LATERAL (SELECT st.state, CASE st.state WHEN 'quotation_approved' THEN 1 WHEN 'token_paid' THEN 2 WHEN 'confirmed' THEN 3
		            WHEN 'packed' THEN 4 WHEN 'invoiced' THEN 5 WHEN 'dispatched' THEN 6 WHEN 'complete' THEN 8 ELSE 0 END AS rank) s
		     JOIN perf_leads l ON l.rn = 1 + (g % 2000);

-- name: SeedPerfInvoices :exec
INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq, number_display, subtotal_paise, tax_paise, grand_total_paise, issued_at, issued_by_membership_id, terms_days, due_on,
		                              company_state_code, place_of_supply, round_off_rule, customer_lead_id, buyer_name, seller_gstin, buyer, seller, payment_details, terms)
		   SELECT gen_random_uuid(), sqlc.arg(tenant_id)::uuid, x.id, 'invoice', '2025-26', row_number() OVER (ORDER BY x.created_at), 'INV/' || row_number() OVER (ORDER BY x.created_at),
		          x.grand_total_paise, 0, x.grand_total_paise, x.invoiced_at, sqlc.arg(membership_id)::uuid, 30, x.invoiced_at::date + 30, '29', '29', false, x.customer_lead_id, 'Perf Buyer', '29ABCDE1234F1Z5', '{}', '{}', '{}', '{}'
		   FROM orders.orders x
		   WHERE x.tenant_id = sqlc.arg(tenant_id)::uuid AND x.state IN ('complete', 'invoiced', 'dispatched');

-- name: SeedPerfSalesLedger :exec
WITH perf_products AS (SELECT id, row_number() OVER (ORDER BY id) AS rn FROM inventory.products WHERE tenant_id = sqlc.arg(tenant_id)::uuid)
INSERT INTO orders.sales_ledger (tenant_id, source_id, line_no, kind, seller_membership_id, customer_lead_id, product_id, occurred_at, paise, quantity, created_by_membership_id)
		   SELECT i.tenant_id, i.id, 0, 'invoice', x.seller_membership_id, x.customer_lead_id, pr.id, i.issued_at, x.subtotal_paise, 10, sqlc.arg(membership_id)::uuid
		   FROM orders.invoices i JOIN orders.orders x ON x.tenant_id = i.tenant_id AND x.id = i.order_id
		   JOIN perf_products pr ON pr.rn = 1 + (x.number_seq % 300)
		   WHERE i.tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: SeedPerfCheques :exec
INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name, amount_paise, cheque_date,
		        received_on, state, deposited_on, cleared_on, created_by_membership_id, recorded_at, updated_at)
		   SELECT md5('perfchq' || x.id::text)::uuid, sqlc.arg(tenant_id)::uuid, x.customer_lead_id, lpad((x.number_seq % 1000000)::text, 6, '0'), 'HDFC Bank',
		          'hdfc bank', 'Perf Drawer', x.grand_total_paise, x.completed_at::date, x.completed_at::date, 'cleared', x.completed_at::date,
		          x.completed_at::date, sqlc.arg(membership_id)::uuid, x.completed_at, x.completed_at
		   FROM orders.orders x WHERE x.tenant_id = sqlc.arg(tenant_id)::uuid AND x.state = 'complete' AND x.completed_at IS NOT NULL
		   AND (extract(epoch FROM x.created_at)::bigint / 1500) % 7 <> 0;

-- name: SeedPerfPayments :exec
INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id,
		        cheque_id, cheque_presentation, customer_lead_id)
		   SELECT gen_random_uuid(), sqlc.arg(tenant_id)::uuid, x.id, 'full', 'cheque', x.grand_total_paise, x.completed_at, x.completed_at, sqlc.arg(membership_id)::uuid,
		          md5('perfchq' || x.id::text)::uuid, 1, x.customer_lead_id
		   FROM orders.orders x WHERE x.tenant_id = sqlc.arg(tenant_id)::uuid AND x.state = 'complete' AND x.completed_at IS NOT NULL
		   AND (extract(epoch FROM x.created_at)::bigint / 1500) % 7 <> 0;

-- name: SeedPerfReceivables :exec
INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise, credited_paise, outstanding_paise, created_by_membership_id, due_on)
		   SELECT i.tenant_id, i.id, i.order_id, o.customer_lead_id, i.number_display, i.issued_at, i.grand_total_paise,
		          COALESCE(p.amount_paise, 0), 0, i.grand_total_paise - COALESCE(p.amount_paise, 0), i.issued_by_membership_id, i.due_on
		   FROM orders.invoices i JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
		   LEFT JOIN orders.payments p ON p.tenant_id = i.tenant_id AND p.order_id = i.order_id
		   WHERE i.tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: SeedPerfConsignmentNotes :exec
INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, docket_number, box_count, weight_grams, expected_delivery_at, dispatched_at, created_at, created_by_membership_id, packed_at)
		   SELECT gen_random_uuid(), sqlc.arg(tenant_id)::uuid, x.id, x.customer_lead_id,
		          CASE x.state WHEN 'complete' THEN 'delivered' WHEN 'dispatched' THEN 'in_transit' WHEN 'packed' THEN 'pending' ELSE 'delivered' END,
		          'Speedline Cargo', 'CN-' || row_number() OVER (ORDER BY x.created_at), 3, 1000,
		          x.created_at + interval '5 days', CASE WHEN x.state <> 'packed' THEN x.created_at + interval '1 day' END, x.created_at + interval '2 hours', sqlc.arg(membership_id)::uuid, x.created_at + interval '2 hours'
		   FROM orders.orders x
		   WHERE x.tenant_id = sqlc.arg(tenant_id)::uuid AND x.state IN ('dispatched', 'packed') OR (x.tenant_id = sqlc.arg(tenant_id)::uuid AND x.state = 'complete' AND (extract(epoch FROM x.created_at)::bigint / 1500) % 4 = 0);

-- name: SeedPerfReminders :exec
WITH perf_leads AS (SELECT id, row_number() OVER (ORDER BY id) AS rn FROM crm.crm_leads WHERE tenant_id = sqlc.arg(tenant_id)::uuid)
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, created_by_membership_id, type, state, due_at, notes, sent_at, marked_sent_by_membership_id, created_at)
		   SELECT gen_random_uuid(), sqlc.arg(tenant_id)::uuid, l.id, sqlc.arg(membership_id)::uuid, sqlc.arg(membership_id)::uuid, 'manual',
		          CASE WHEN g % 20 = 0 THEN 'pending' ELSE 'sent' END,
		          now() + ((g % 40) - 20) * interval '3 hours', 'call',
		          CASE WHEN g % 20 <> 0 THEN timestamptz '2026-04-01' END, CASE WHEN g % 20 <> 0 THEN sqlc.arg(membership_id)::uuid END, timestamptz '2025-05-01'
		   FROM generate_series(1, 3000) g JOIN perf_leads l ON l.rn = 1 + (g % 2000);
