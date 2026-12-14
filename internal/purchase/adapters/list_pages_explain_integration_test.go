//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:raw-sql-justified — seeds thousands of rows per table in one statement as the schema owner (FK
// triggers off: the plan, not the document graph, is under test) and plans the SHIPPED statement text.

package adapters_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// ADR 0038 for Purchase (lane PL, controller ruling 2026-12-14): every list reads its page through an index
// keyed by the page's equality filter, then its keyset order, beside the long tail of small companies a SaaS
// table holds (5,000 companies of one row each).
//
//   - A filter whose rows span many pages walks that index in page order and stops at the page: no Sort.
//   - A filter smaller than a page may be read whole and sorted (a bitmap read and a top-N sort): the read
//     is bounded by that set, which the index's condition proves.
//   - A supplier search walks each named supplier's index to the page and merges the pages: one Sort, of at
//     most (suppliers x page) rows, never the suppliers' whole history.
//   - No read covers the company's or a supplier's whole history to answer one page, and nothing is read by
//     a sequential scan.
//
// Only the custom plan is gated, the plan production runs: every list reader plans each call with its
// values (plan_cache_mode = force_custom_plan, pinned by TestPurchaseListReaders_PlanCustom), so no list
// read ever runs a generic plan. A generic plan prices the company at 1 / n_distinct(tenant_id), a few
// rows beside the tail, and then a bitmap read of the company and a sort costs a hair under the ordered
// walk (lane PL report): that is why the readers plan custom.
//
// The seed (5 companies of 6,000 documents a table, 40 suppliers each with documents): company pk0 has a
// large supplier (supbig, half its documents: many pages) and a small one (supfew, 30 documents: under a
// page); a common order state (received) and a rare one (cancelled, 30 orders).
func TestPurchaseListPages_ReadTheirPageInOrder(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tables := []string{"bill_receipts", "purchase_orders", "goods_receipts", "item_last_purchases", "bills", "supplier_payments", "debit_notes", "jobwork_challans", "opening_payables", "suppliers", "materials"}
	tail := pgtest.Tail{Seed: "pk", From: 5, To: 5004, Each: 1, Like: pgtest.Company("pk", 0)}
	var seeded []pgtest.Rows
	for _, table := range tables {
		seeded = append(seeded, pgtest.Rows{Table: "purchase." + table, Where: `tenant_id IN (SELECT md5('pk' || g)::uuid FROM generate_series(0, 4) g)`}, tail.Rows("purchase."+table))
	}
	sharedPG.GiveBack(t, seeded...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)

	// document g belongs to company g % 5; in pk0 (g % 5 = 0) supfew takes g % 1000 = 5 and supbig half the rest
	const supplier = `CASE WHEN g % 1000 = 5 THEN md5('supfew') WHEN g % 5 = 0 AND (g / 25) % 2 = 0 THEN md5('supbig')
	                       ELSE md5('sup' || (1 + g % 200)) END::uuid`
	seed := []string{
		`INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
		   SELECT md5('sup' || g)::uuid, md5('pk' || (g % 5))::uuid, 'Supplier ' || g, CASE WHEN g % 1000 = 0 THEN 'manufacturer' ELSE 'other' END,
		          CASE WHEN g % 20 = 5 THEN '' ELSE '29' END, g % 10 <> 0, 0,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 20000) g
		 UNION ALL
		   SELECT md5(n)::uuid, md5('pk0')::uuid, n, 'other', '29', true, 0, now(), now(), gen_random_uuid()
		   FROM unnest(ARRAY['supbig', 'supfew']) n`,
		`INSERT INTO purchase.materials (id, tenant_id, name, name_key, unit, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, 'Material ' || g, 'material ' || g, 'nos', 0,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 6000) g`,
		`INSERT INTO purchase.purchase_orders (id, tenant_id, number_seq, supplier_id, state, expected_on, lines, total_paise, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, ` + supplier + `,
		          CASE WHEN g % 1000 = 10 THEN 'cancelled' ELSE (ARRAY['draft','placed','part_received','received'])[1 + (g / 5) % 4] END,
		          current_date + (g % 30), '[]'::jsonb, 100, 0, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.goods_receipts (id, tenant_id, number_seq, supplier_id, supplier_ref, received_on, billing, lines, version, created_at, created_by_membership_id, status, requested_at)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, ` + supplier + `, 'CH-' || g, current_date,
		          (ARRAY['unbilled','part_billed','billed','billed','billed'])[1 + (g / 5) % 5],
		          jsonb_build_array(jsonb_build_object('item_id', md5('item' || (g % 400))::uuid::text, 'kind', 'product', 'rate_paise', 100)), 0,
		          now() - (g || ' minutes')::interval, gen_random_uuid(), 'received', now()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.bills (id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review, supplier_state, company_state,
		        lines, taxable_paise, cgst_paise, sgst_paise, igst_paise, total_paise, paid_paise, debited_paise, outstanding_paise, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, ` + supplier + `, 'INV' || g, 'INV' || g, '2026-27', current_date, current_date + (g % 90) - 30, 'ok', '29', '29',
		          '[]'::jsonb, 100, 0, 0, 0, 100, CASE WHEN (g / 5) % 10 = 0 THEN 100 ELSE 0 END, 0, CASE WHEN (g / 5) % 10 = 0 THEN 0 ELSE 100 END, 0,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.bill_receipts (tenant_id, goods_receipt_id, bill_id, created_at, created_by_membership_id)
		   SELECT b.tenant_id, md5('grn' || (b.number_seq % 9000))::uuid, b.id, b.created_at, b.created_by_membership_id
		   FROM purchase.bills b WHERE b.tenant_id IN (SELECT md5('pk' || g)::uuid FROM generate_series(0, 4) g)`,
		`INSERT INTO purchase.item_last_purchases (tenant_id, kind, item_id, supplier_id, rate_paise, received_on, goods_receipt_id, version, updated_at, created_by_membership_id)
		   SELECT md5('pk' || (g % 5))::uuid, 'product', md5('item' || g)::uuid, md5('sup' || (1 + g % 200))::uuid, 100, current_date,
		          gen_random_uuid(), 0, now(), gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, paid_on, allocations, on_account_paise, created_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, ` + supplier + `, 100, 'neft', current_date, '[]'::jsonb, 0,
		          now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.debit_notes (id, tenant_id, number_seq, supplier_id, reason, lines, taxable_paise, amount_paise, created_at, created_by_membership_id, status, requested_at)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, ` + supplier + `, 'short', '[]'::jsonb, 100, 100,
		          now() - (g || ' minutes')::interval, gen_random_uuid(), 'issued', now()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.jobwork_challans (id, tenant_id, number_seq, job_worker_id, challan_date, state, lines, total_value_paise, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, ` + supplier + `, current_date - (g % 730), (ARRAY['open','closed'])[1 + (g / 5) % 2], '[]'::jsonb, 100, 0,
		          now() - (g || ' minutes')::interval, now() - ((g % 730) || ' days')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		// what each company owed at the cut-over: one in ten an advance (a difference, one per supplier), one in
		// ten settled, one in twenty a bill imported without its number (750 of pk0's: many pages)
		`INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days, open_paise, paid_paise, outstanding_paise,
		        import_id, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, CASE WHEN g % 10 = 1 THEN md5('sup' || g)::uuid ELSE ` + supplier + ` END,
		          CASE WHEN g % 10 = 1 THEN 'difference' ELSE 'bill' END,
		          CASE WHEN g % 10 = 1 OR g % 20 = 5 THEN '' ELSE 'OLD' || g END, current_date - 120 + (g % 90), current_date - 90 + (g % 90), 30,
		          CASE WHEN g % 10 = 1 THEN -100 ELSE 100 END, CASE WHEN g % 10 = 2 THEN 100 ELSE 0 END,
		          CASE WHEN g % 10 = 1 THEN -100 WHEN g % 10 = 2 THEN 0 ELSE 100 END,
		          md5('import' || (g % 5))::uuid, 0, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 15000) g`,
	}
	for _, s := range seed {
		_, err = owner.Exec(ctx, s)
		require.NoError(t, err)
	}
	for _, table := range tables {
		pgtest.SeedTail(t, owner, tail, "purchase."+table) // and analysed
	}
	var tid, big, few, item, grn string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pk0')::uuid::text, md5('supbig')::uuid::text, md5('supfew')::uuid::text,
		md5('item5')::uuid::text, md5('grn5')::uuid::text`).Scan(&tid, &big, &few, &item, &grn))
	// GOR-M9: a broad search names as many suppliers as it may (query.MaxSearchSuppliers, 50), here all 40 of
	// pk0's other suppliers with documents and ten more
	var broad []string
	require.NoError(t, owner.QueryRow(ctx, `SELECT array_agg(md5('sup' || (1 + 5 * k))::uuid::text ORDER BY k) FROM generate_series(0, 49) k`).Scan(&broad))
	farFuture := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	today := time.Now().UTC()
	page := func(extra map[string]any) map[string]any {
		m := map[string]any{"tenant_id": tid, "cursor_created_at": farFuture, "cursor_id": "ffffffff-ffff-ffff-ffff-ffffffffffff", "row_limit": 51}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	payables := func(extra map[string]any) map[string]any {
		m := map[string]any{"tenant_id": tid, "today": today, "cursor_due_on": time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC),
			"cursor_id": "00000000-0000-0000-0000-000000000000", "row_limit": 51, "missing_bill_number": false}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	suppliers := func(extra map[string]any) map[string]any {
		return page(mergeArgs(map[string]any{"active_filter": "", "kind": "", "missing": "", "restrict_ids": false, "ids": []string{}}, extra))
	}
	const (
		tenant   = "tenant_id = "
		keyset   = "ROW(created_at, id) < "
		bySup    = "supplier_id = "
		byWorker = "job_worker_id = "
		byNumber = "number_seq = "
		dueAfter = "ROW(due_on, id) > "
	)
	for _, tc := range []listCase{
		{"suppliers", "sql/suppliers.sql", "ListSuppliersPage", suppliers(nil), reads{"idx_purchase_suppliers_tenant_created": {tenant, keyset}}, walk},
		{"suppliers named by a search", "sql/suppliers.sql", "ListSuppliersPage", suppliers(map[string]any{"restrict_ids": true, "ids": []string{big}}), reads{"suppliers_pkey": {"id = ANY"}}, bounded},
		// a filter of the supplier list walks the company's suppliers in page order: the master list, which the pickers
		// read whole (ListSupplierOptions), not a history; a kind reads its own rows (a rare kind is a few)
		{"inactive suppliers", "sql/suppliers.sql", "ListSuppliersPage", suppliers(map[string]any{"active_filter": "inactive"}), reads{"idx_purchase_suppliers_tenant_created": {tenant, keyset}}, walk},
		{"manufacturers", "sql/suppliers.sql", "ListSuppliersPage", suppliers(map[string]any{"kind": "manufacturer"}), reads{"idx_purchase_suppliers_tenant_kind_created": {tenant, "kind = "}}, bounded},
		{"other suppliers", "sql/suppliers.sql", "ListSuppliersPage", suppliers(map[string]any{"kind": "other"}), reads{"idx_purchase_suppliers_tenant_created": {tenant, keyset}}, walk},
		{"manufacturers without a licence", "sql/suppliers.sql", "ListSuppliersPage", suppliers(map[string]any{"missing": "mfg_licence"}), reads{"idx_purchase_suppliers_tenant_kind_created": {tenant, "kind = "}}, bounded},
		{"suppliers without a state", "sql/suppliers.sql", "ListSuppliersPage", suppliers(map[string]any{"missing": "state"}), reads{"idx_purchase_suppliers_tenant_created": {tenant, keyset}}, walk},
		{"materials", "sql/materials.sql", "ListMaterialsPage", page(map[string]any{"active_filter": ""}), reads{"idx_purchase_materials_tenant_created": {tenant, keyset}}, walk},

		{"orders", "sql/purchase_orders.sql", "ListPurchaseOrdersPage", page(nil), reads{"idx_purchase_po_tenant_created": {tenant, keyset}}, walk},
		{"orders in a common state", "sql/purchase_orders.sql", "ListPurchaseOrdersPage", page(map[string]any{"state": "received"}), reads{"idx_purchase_po_tenant_state_created": {tenant, "state = ", keyset}}, walk},
		{"orders in a rare state", "sql/purchase_orders.sql", "ListPurchaseOrdersPage", page(map[string]any{"state": "cancelled"}), reads{"idx_purchase_po_tenant_state_created": {tenant, "state = "}}, bounded},
		{"orders of a large supplier", "sql/purchase_orders.sql", "ListPurchaseOrdersPage", page(map[string]any{"supplier_id": big}), reads{"idx_purchase_po_tenant_supplier_created": {tenant, bySup, keyset}}, walk},
		{"orders of a small supplier", "sql/purchase_orders.sql", "ListPurchaseOrdersPage", page(map[string]any{"supplier_id": few}), reads{"idx_purchase_po_tenant_supplier_created": {tenant, bySup}}, bounded},
		{"orders of a large supplier in a state", "sql/purchase_orders.sql", "ListPurchaseOrdersPage", page(map[string]any{"state": "received", "supplier_id": big}), reads{"idx_purchase_po_tenant_supplier_state_created": {tenant, bySup, "state = ", keyset}}, walk},
		{"an order by its number", "sql/purchase_orders.sql", "ListPurchaseOrdersPage", page(map[string]any{"number_seq": 4240}), reads{"purchase_orders_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"orders of a broad search", "sql/purchase_orders.sql", "ListPurchaseOrdersPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), reads{"idx_purchase_po_tenant_supplier_created": {tenant, bySup, keyset}}, merge},

		{"orders awaiting goods", "sql/purchase_orders.sql", "ListAwaitingOrdersPage", page(nil), reads{"idx_purchase_po_awaiting_created": {tenant, keyset}}, walk},
		{"orders awaiting goods of a large supplier", "sql/purchase_orders.sql", "ListAwaitingOrdersPage", page(map[string]any{"supplier_id": big}), reads{"idx_purchase_po_supplier_awaiting": {tenant, bySup, keyset}}, walk},
		{"orders awaiting goods of a small supplier", "sql/purchase_orders.sql", "ListAwaitingOrdersPage", page(map[string]any{"supplier_id": few}), reads{"idx_purchase_po_supplier_awaiting": {tenant, bySup}}, bounded},
		{"an order awaiting goods by its number", "sql/purchase_orders.sql", "ListAwaitingOrdersPage", page(map[string]any{"number_seq": 4240}), reads{"purchase_orders_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"orders awaiting goods of a broad search", "sql/purchase_orders.sql", "ListAwaitingOrdersPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), reads{"idx_purchase_po_supplier_awaiting": {tenant, bySup, keyset}}, merge},

		{"receipts", "sql/goods_receipts.sql", "ListGoodsReceiptsPage", page(nil), reads{"idx_purchase_grn_tenant_created": {tenant, keyset}}, walk},
		{"receipts of a large supplier", "sql/goods_receipts.sql", "ListGoodsReceiptsPage", page(map[string]any{"supplier_id": big}), reads{"idx_purchase_grn_tenant_supplier_created": {tenant, bySup, keyset}}, walk},
		{"receipts of a small supplier", "sql/goods_receipts.sql", "ListGoodsReceiptsPage", page(map[string]any{"supplier_id": few}), reads{"idx_purchase_grn_tenant_supplier_created": {tenant, bySup}}, bounded},
		{"a receipt by its number", "sql/goods_receipts.sql", "ListGoodsReceiptsPage", page(map[string]any{"number_seq": 4240}), reads{"goods_receipts_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"receipts of a broad search", "sql/goods_receipts.sql", "ListGoodsReceiptsPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), reads{"idx_purchase_grn_tenant_supplier_created": {tenant, bySup, keyset}}, merge},

		{"receipts to bill", "sql/goods_receipts.sql", "ListGoodsReceiptsToBillPage", page(nil), reads{"idx_purchase_grn_to_bill": {tenant, keyset}}, walk},
		{"receipts to bill of a large supplier", "sql/goods_receipts.sql", "ListGoodsReceiptsToBillPage", page(map[string]any{"supplier_id": big}), reads{"idx_purchase_grn_supplier_to_bill": {tenant, bySup, keyset}}, walk},
		{"receipts to bill of a small supplier", "sql/goods_receipts.sql", "ListGoodsReceiptsToBillPage", page(map[string]any{"supplier_id": few}), reads{"idx_purchase_grn_supplier_to_bill": {tenant, bySup}}, bounded},
		{"a receipt to bill by its number", "sql/goods_receipts.sql", "ListGoodsReceiptsToBillPage", page(map[string]any{"number_seq": 4240}), reads{"goods_receipts_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"receipts to bill of a broad search", "sql/goods_receipts.sql", "ListGoodsReceiptsToBillPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), reads{"idx_purchase_grn_supplier_to_bill": {tenant, bySup, keyset}}, merge},

		{"bills", "sql/bills.sql", "ListBillsPage", page(nil), reads{"idx_purchase_bills_tenant_created": {tenant, keyset}}, walk},
		{"bills of a large supplier", "sql/bills.sql", "ListBillsPage", page(map[string]any{"supplier_id": big}), reads{"idx_purchase_bills_tenant_supplier_created": {tenant, bySup, keyset}}, walk},
		{"bills of a small supplier", "sql/bills.sql", "ListBillsPage", page(map[string]any{"supplier_id": few}), reads{"idx_purchase_bills_tenant_supplier_created": {tenant, bySup}}, bounded},
		{"a bill by its number", "sql/bills.sql", "ListBillsPage", page(map[string]any{"number_seq": 4240}), reads{"bills_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"bills of a broad search", "sql/bills.sql", "ListBillsPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), reads{"idx_purchase_bills_tenant_supplier_created": {tenant, bySup, keyset}}, merge},

		{"payments", "sql/payments.sql", "ListSupplierPaymentsPage", page(nil), reads{"idx_purchase_payments_tenant_created": {tenant, keyset}}, walk},
		{"payments of a large supplier", "sql/payments.sql", "ListSupplierPaymentsPage", page(map[string]any{"supplier_id": big}), reads{"idx_purchase_payments_tenant_supplier_created": {tenant, bySup, keyset}}, walk},
		{"payments of a small supplier", "sql/payments.sql", "ListSupplierPaymentsPage", page(map[string]any{"supplier_id": few}), reads{"idx_purchase_payments_tenant_supplier_created": {tenant, bySup}}, bounded},

		{"debit notes", "sql/payments.sql", "ListDebitNotesPage", page(nil), reads{"idx_purchase_dn_tenant_created": {tenant, keyset}}, walk},
		{"debit notes of a large supplier", "sql/payments.sql", "ListDebitNotesPage", page(map[string]any{"supplier_id": big}), reads{"idx_purchase_dn_tenant_supplier_created": {tenant, bySup, keyset}}, walk},
		{"debit notes of a small supplier", "sql/payments.sql", "ListDebitNotesPage", page(map[string]any{"supplier_id": few}), reads{"idx_purchase_dn_tenant_supplier_created": {tenant, bySup}}, bounded},
		{"a debit note by its number", "sql/payments.sql", "ListDebitNotesPage", page(map[string]any{"number_seq": 4240}), reads{"debit_notes_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"debit notes of a broad search", "sql/payments.sql", "ListDebitNotesPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), reads{"idx_purchase_dn_tenant_supplier_created": {tenant, bySup, keyset}}, merge},

		{"challans", "sql/jobwork.sql", "ListJobworkChallansPage", page(map[string]any{"open_only": false}), reads{"idx_purchase_jw_tenant_created": {tenant, keyset}}, walk},
		{"open challans", "sql/jobwork.sql", "ListJobworkChallansPage", page(map[string]any{"open_only": true}), reads{"idx_purchase_jw_open_created": {tenant, keyset}}, walk},
		{"challans of a large job worker", "sql/jobwork.sql", "ListJobworkChallansPage", page(map[string]any{"open_only": false, "job_worker_id": big}), reads{"idx_purchase_jw_tenant_worker_created": {tenant, byWorker, keyset}}, walk},
		{"challans of a small job worker", "sql/jobwork.sql", "ListJobworkChallansPage", page(map[string]any{"open_only": false, "job_worker_id": few}), reads{"idx_purchase_jw_tenant_worker_created": {tenant, byWorker}}, bounded},
		{"open challans of a large job worker", "sql/jobwork.sql", "ListJobworkChallansPage", page(map[string]any{"open_only": true, "job_worker_id": big}), reads{"idx_purchase_jw_worker_open_created": {tenant, byWorker, keyset}}, walk},
		{"a challan by its number", "sql/jobwork.sql", "ListJobworkChallansPage", page(map[string]any{"open_only": false, "number_seq": 4240}), reads{"jobwork_challans_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"challans of a broad search", "sql/jobwork.sql", "ListJobworkChallansPageOfSuppliers", page(map[string]any{"open_only": false, "supplier_ids": broad}), reads{"idx_purchase_jw_tenant_worker_created": {tenant, byWorker, keyset}}, merge},

		// each arm walks its own payables index to the page; the two pages merge in due-date order
		{"payables", "sql/bills.sql", "ListPayablesPage", payables(nil),
			reads{"idx_purchase_bills_payables": {tenant, dueAfter}, "idx_purchase_opening_payables_payables": {tenant, dueAfter}}, walk},
		{"payables of a large supplier", "sql/bills.sql", "ListPayablesPage", payables(map[string]any{"supplier_id": big}),
			reads{"idx_purchase_bills_supplier_payables": {tenant, bySup, dueAfter}, "idx_purchase_opening_payables_supplier_payables": {tenant, bySup, dueAfter}}, walk},
		{"payables of a small supplier", "sql/bills.sql", "ListPayablesPage", payables(map[string]any{"supplier_id": few}),
			reads{"idx_purchase_bills_supplier_payables": {tenant, bySup}, "idx_purchase_opening_payables_supplier_payables": {tenant, bySup}}, bounded},
		// an ageing bucket is a due-date range of the payables index, not a filter over every open payable
		{"payables 1 to 15 days past due", "sql/bills.sql", "ListPayablesPage", payables(map[string]any{"min_days_past_due": 1, "max_days_past_due": 15}),
			reads{"idx_purchase_bills_payables": {tenant, "due_on >= ", "due_on <= ", dueAfter}, "idx_purchase_opening_payables_payables": {tenant, "due_on >= ", "due_on <= ", dueAfter}}, walk},
		// ?missing=bill_number: only the opening arm reads, through the partial index of the unnumbered bills
		{"opening bills without a number", "sql/bills.sql", "ListPayablesPage", payables(map[string]any{"missing_bill_number": true}),
			reads{"idx_purchase_opening_payables_unnumbered": {tenant, dueAfter}}, walk},

		// a supplier's ledger: each document walks the supplier's index to the page; the pages merge
		{"a large supplier's statement", "sql/bills.sql", "SupplierStatement", page(map[string]any{"supplier_id": big}),
			reads{"idx_purchase_bills_tenant_supplier_created": {tenant, bySup, keyset}, "idx_purchase_payments_tenant_supplier_created": {tenant, bySup, keyset},
				"idx_purchase_dn_tenant_supplier_created": {tenant, bySup, keyset}, "idx_purchase_opening_payables_supplier": {tenant, bySup, keyset}}, merge},

		// ITC-04: an export of one period, bounded by its dates; its rows are the challans' lines, sorted
		{"ITC-04 goods sent", "sql/jobwork.sql", "Itc04Sent", map[string]any{"tenant_id": tid, "from_date": today.AddDate(0, -1, 0), "to_date": today, "row_limit": 10001},
			reads{"idx_purchase_jw_tenant_date": {tenant, "challan_date >= ", "challan_date <= "}}, bounded},
		{"ITC-04 goods received", "sql/jobwork.sql", "Itc04ReceivedRows", map[string]any{"tenant_id": tid, "from_date": today.AddDate(0, -1, 0), "to_date": today, "row_limit": 10001},
			reads{"idx_purchase_jw_tenant_updated": {tenant, "updated_at >= "}}, bounded},

		// the reorder suggestions probe the items' last purchases; the bills of a receipt probe the link and each bill
		{"last purchases of items", "sql/summary.sql", "LastPurchasesOfItems", map[string]any{"tenant_id": tid, "kind": "product", "item_ids": []string{item}},
			reads{"item_last_purchases_pkey": {tenant}}, bounded},
		{"bills of a receipt", "sql/bills.sql", "BillsOfReceipt", map[string]any{"tenant_id": tid, "grn_id": grn, "row_limit": 50},
			reads{"bill_receipts_pkey": {tenant, "goods_receipt_id = "}, "bills_pkey": {"id = "}}, bounded},
		{"supplier ids by name", "sql/suppliers.sql", "SearchSupplierIDsByName", map[string]any{"tenant_id": tid, "name_prefix": "supplier 12", "row_limit": 51},
			reads{"idx_purchase_suppliers_tenant_name_key": {tenant, "name_key >= "}}, walk},
	} {
		st := pgtest.ShippedStatement(t, tc.file, tc.stmt)
		if slices.Contains(namesItsSupplier, tc.stmt) {
			// each page row carries its supplier's name: one probe of the supplier's key a row, after the page
			tc.reads["suppliers_pkey"] = []string{"id = "}
		}
		dbtx, err := purchasePool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tid)
		got, err := st.Plan(ctx, dbtx, st.Args(t, nil, tc.named)...)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		requirePage(t, tc, got)
	}
}

// reads is what a plan may read: each index (exactly these, every one read) with the terms its Index Cond
// must carry, which is the bound of that read.
type reads map[string][]string

// shape is how a page may be assembled from its reads.
type shape int

const (
	// walk: every read walks its index in page order (an Index Scan or Index Only Scan) and nothing sorts.
	walk shape = iota
	// bounded: a set smaller than a page (or one key): read whole and sorted, the read bounded by its Index Cond.
	bounded
	// merge: one walk per supplier (or per document of a ledger), each in page order, and one Sort of their pages.
	merge
)

type listCase struct {
	name, file, stmt string
	named            map[string]any
	reads            reads
	shape            shape
}

// requirePage holds a custom plan to its case: the indexes read (exactly), each read's bound, no sequential
// scan, and the sorts its shape allows.
func requirePage(t *testing.T, tc listCase, plan string) {
	t.Helper()
	want := make([]string, 0, len(tc.reads))
	for index := range tc.reads {
		want = append(want, index)
	}
	slices.Sort(want)
	if got := pgtest.IndexNames(plan); !slices.Equal(got, want) {
		t.Errorf("%s (%s) reads %v, want exactly %v:\n%s", tc.name, tc.stmt, got, want, plan)
		return
	}
	sorts := 0
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		switch {
		case n.NodeType == "Seq Scan":
			t.Errorf("%s (%s) scans %s:\n%s", tc.name, tc.stmt, n.Relation, plan)
		case strings.HasSuffix(n.NodeType, "Sort") && !sortsNothing(n):
			sorts++
		}
		bound, ok := tc.reads[n.IndexName]
		if n.IndexName == "" || !ok {
			return
		}
		for _, term := range bound {
			if !strings.Contains(n.IndexCond, term) {
				t.Errorf("%s (%s) reads %s without %q in its Index Cond %q:\n%s", tc.name, tc.stmt, n.IndexName, term, n.IndexCond, plan)
			}
		}
		if tc.shape != bounded && n.NodeType != "Index Scan" && n.NodeType != "Index Only Scan" {
			t.Errorf("%s (%s) reads %s by %s, not a walk in page order:\n%s", tc.name, tc.stmt, n.IndexName, n.NodeType, plan)
		}
	})
	switch {
	case tc.shape == walk && sorts > 0:
		t.Errorf("%s (%s) sorts what it read instead of walking to the page:\n%s", tc.name, tc.stmt, plan)
	case tc.shape == merge && sorts > 1:
		t.Errorf("%s (%s) sorts %d times; its walks merge with one sort at most:\n%s", tc.name, tc.stmt, sorts, plan)
	}
}

func mergeArgs(base, extra map[string]any) map[string]any {
	for k, v := range extra {
		base[k] = v
	}
	return base
}

// namesItsSupplier are the statements whose rows carry the supplier's (or job worker's) name.
var namesItsSupplier = []string{
	"ListPurchaseOrdersPage", "ListPurchaseOrdersPageOfSuppliers", "ListAwaitingOrdersPage", "ListAwaitingOrdersPageOfSuppliers",
	"ListGoodsReceiptsPage", "ListGoodsReceiptsPageOfSuppliers", "ListGoodsReceiptsToBillPage", "ListGoodsReceiptsToBillPageOfSuppliers",
	"ListBillsPage", "ListBillsPageOfSuppliers", "ListSupplierPaymentsPage", "ListDebitNotesPage", "ListDebitNotesPageOfSuppliers",
	"ListJobworkChallansPage", "ListJobworkChallansPageOfSuppliers", "ListPayablesPage", "Itc04Sent", "Itc04ReceivedRows", "LastPurchasesOfItems",
}

// sortsNothing is a sort over a branch the plan proved empty (a Result whose one-time filter is false): the
// payables arm of the bills when the page asks for the opening bills without a number.
func sortsNothing(n pgtest.PlanNode) bool {
	return len(n.Plans) == 1 && n.Plans[0].NodeType == "Result" && n.Plans[0].OneTimeFilter == "false"
}

// TestPurchaseListReaders_PlanCustom pins the mode every purchase list read plans in: custom, with the
// call's values (plan_cache_mode = force_custom_plan, the orders readers' mechanism). The list plan gate
// (TestPurchaseListPages_ReadTheirPageInOrder) plans the custom plan only; this is what makes that the
// plan production runs. Each read runs inside a tenant transaction, so the mode it set is still visible.
func TestPurchaseListReaders_PlanCustom(t *testing.T) {
	pool := purchasePool(t)
	tr := pg.NewTransactor(pool)
	base := adapters.NewReader(pool, tr)
	tid := tenant.ID(uuid.NewString())
	page := query.Page{PageSize: 50}
	// a search that named two suppliers reads the lists' OfSuppliers statements
	searched := query.Page{PageSize: 50, Search: query.Search{Restricted: true, SupplierIDs: []string{uuid.NewString(), uuid.NewString()}}}
	reads := map[string]func(ctx context.Context) error{
		"suppliers": func(ctx context.Context) error {
			_, err := adapters.SupplierReader{Reader: base}.ListPage(ctx, tid, query.SupplierFilter{}, page)
			return err
		},
		"materials": func(ctx context.Context) error {
			_, err := adapters.MaterialReader{Reader: base}.ListPage(ctx, tid, "", page)
			return err
		},
		"material movements": func(ctx context.Context) error {
			_, err := adapters.MaterialReader{Reader: base}.Movements(ctx, tid, uuid.NewString(), page)
			return err
		},
		"orders": func(ctx context.Context) error {
			_, err := adapters.OrderReader{Reader: base}.ListPage(ctx, tid, []string{"received"}, "", page)
			return err
		},
		"orders awaiting goods": func(ctx context.Context) error {
			_, err := adapters.OrderReader{Reader: base}.ListPage(ctx, tid, []string{"placed", "part_received"}, "", page)
			return err
		},
		"orders of a search": func(ctx context.Context) error {
			_, err := adapters.OrderReader{Reader: base}.ListPage(ctx, tid, nil, "", searched)
			return err
		},
		"receipts to bill": func(ctx context.Context) error {
			_, err := adapters.ReceiptReader{Reader: base}.ListPage(ctx, tid, query.ReceiptFilter{ToBill: true}, page)
			return err
		},
		"receipts of a search": func(ctx context.Context) error {
			_, err := adapters.ReceiptReader{Reader: base}.ListPage(ctx, tid, query.ReceiptFilter{}, searched)
			return err
		},
		"bills of a search": func(ctx context.Context) error {
			_, err := adapters.BillReader{Reader: base}.ListPage(ctx, tid, "", searched)
			return err
		},
		"payables": func(ctx context.Context) error {
			_, err := adapters.BillReader{Reader: base}.Payables(ctx, tid, query.PayablesFilter{Today: time.Now()}, page)
			return err
		},
		"payments": func(ctx context.Context) error {
			_, err := adapters.PaymentReader{Reader: base}.ListPage(ctx, tid, "", page)
			return err
		},
		"debit notes of a search": func(ctx context.Context) error {
			_, err := adapters.DebitNoteReader{Reader: base}.ListPage(ctx, tid, "", searched)
			return err
		},
		"supplier statement": func(ctx context.Context) error {
			_, err := adapters.StatementReader{Reader: base}.Statement(ctx, tid, uuid.NewString(), page)
			return err
		},
		"challans of a search": func(ctx context.Context) error {
			_, err := adapters.JobWorkReader{Reader: base}.ListPage(ctx, tid, true, "", searched)
			return err
		},
		"ITC-04": func(ctx context.Context) error {
			_, err := adapters.JobWorkReader{Reader: base}.Itc04(ctx, tid, time.Now().AddDate(0, -3, 0), time.Now(), 100)
			return err
		},
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) { // arch-test:serial — one shared pool, a read each
			var mode string
			if err := tr.WithinTenantTx(t.Context(), tid.String(), func(ctx context.Context) error {
				if err := read(ctx); err != nil {
					return err
				}
				tx, _ := pg.TxFromContext(ctx)
				return tx.QueryRow(ctx, `SELECT current_setting('plan_cache_mode')`).Scan(&mode)
			}); err != nil {
				t.Fatalf("read: %v", err)
			}
			if mode != "force_custom_plan" {
				t.Errorf("the %s list read plans in mode %q, want force_custom_plan", name, mode)
			}
		})
	}
}
