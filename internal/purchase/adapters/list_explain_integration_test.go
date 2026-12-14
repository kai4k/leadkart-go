//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:raw-sql-justified — seeds thousands of rows per table in one statement as the schema owner (FK
// triggers off: the plan, not the document graph, is under test) and plans the SHIPPED statement text.

package adapters_test

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// ADR 0038 for Purchase: every keyset list reads its own index under a custom and a generic plan, with
// realistic statistics (5 companies, 6,000 rows each of the table, over 40 suppliers), never a sequential
// scan and never another table's index standing in.
//
// The two optional filters of a list stay catch-all terms ("$n IS NULL OR col = $n"), so the plan test runs
// the shipped text under both plan modes, as the Orders and Dispatch lists do.
func TestPurchaseKeysetLists_UseTheirIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tables := []string{"bill_receipts", "purchase_orders", "goods_receipts", "item_last_purchases", "bills", "supplier_payments", "debit_notes", "jobwork_challans", "opening_payables", "suppliers", "materials"}
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one row each
	tail := pgtest.Tail{Seed: "pk", From: 5, To: 5004, Each: 1, Like: pgtest.Company("pk", 0)}
	var seeded []pgtest.Rows
	for _, table := range tables {
		seeded = append(seeded, pgtest.Rows{Table: "purchase." + table, Where: `tenant_id IN (SELECT md5('pk' || g)::uuid FROM generate_series(0, 4) g)`}, tail.Rows("purchase."+table))
	}
	sharedPG.GiveBack(t, seeded...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)

	seed := []string{
		`INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
		   SELECT md5('sup' || g)::uuid, md5('pk' || (g % 5))::uuid, 'Supplier ' || g, 'other', '29', true, 0,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 20000) g`,
		`INSERT INTO purchase.materials (id, tenant_id, name, name_key, unit, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, 'Material ' || g, 'material ' || g, 'nos', 0,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 6000) g`,
		`INSERT INTO purchase.purchase_orders (id, tenant_id, number_seq, supplier_id, state, expected_on, lines, total_paise, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, md5('sup' || (1 + g % 200))::uuid,
		          (ARRAY['draft','placed','part_received','received','cancelled'])[1 + g % 5], current_date + (g % 30), '[]'::jsonb, 100, 0,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.goods_receipts (id, tenant_id, number_seq, supplier_id, supplier_ref, received_on, billing, lines, version, created_at, created_by_membership_id, status, requested_at)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, md5('sup' || (1 + g % 200))::uuid, 'CH-' || g, current_date,
		          (ARRAY['unbilled','part_billed','billed','billed','billed'])[1 + g % 5],
		          jsonb_build_array(jsonb_build_object('item_id', md5('item' || (g % 400))::uuid::text, 'kind', 'product', 'rate_paise', 100)), 0,
		          now() - (g || ' minutes')::interval, gen_random_uuid(), 'received', now()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.bills (id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review, supplier_state, company_state,
		        lines, taxable_paise, cgst_paise, sgst_paise, igst_paise, total_paise, paid_paise, debited_paise, outstanding_paise, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, md5('sup' || (1 + g % 200))::uuid, 'INV' || g, 'INV' || g, '2026-27', current_date, current_date + (g % 90) - 30, 'ok', '29', '29',
		          '[]'::jsonb, 100, 0, 0, 0, 100, CASE WHEN g % 10 = 0 THEN 100 ELSE 0 END, 0, CASE WHEN g % 10 = 0 THEN 0 ELSE 100 END, 0,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.bill_receipts (tenant_id, goods_receipt_id, bill_id, created_at, created_by_membership_id)
		   SELECT b.tenant_id, md5('grn' || (b.number_seq % 9000))::uuid, b.id, b.created_at, b.created_by_membership_id
		   FROM purchase.bills b WHERE b.tenant_id IN (SELECT md5('pk' || g)::uuid FROM generate_series(0, 4) g)`,
		`INSERT INTO purchase.item_last_purchases (tenant_id, kind, item_id, supplier_id, rate_paise, received_on, goods_receipt_id, version, updated_at, created_by_membership_id)
		   SELECT md5('pk' || (g % 5))::uuid, 'product', md5('item' || g)::uuid, md5('sup' || (1 + g % 200))::uuid, 100, current_date,
		          gen_random_uuid(), 0, now(), gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, paid_on, on_account_paise, created_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, md5('sup' || (1 + g % 200))::uuid, 100, 'neft', current_date, 0,
		          now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.debit_notes (id, tenant_id, number_seq, supplier_id, reason, lines, taxable_paise, amount_paise, created_at, created_by_membership_id, status, requested_at)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, md5('sup' || (1 + g % 200))::uuid, 'short', '[]'::jsonb, 100, 100,
		          now() - (g || ' minutes')::interval, gen_random_uuid(), 'issued', now()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.jobwork_challans (id, tenant_id, number_seq, job_worker_id, challan_date, state, lines, total_value_paise, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, md5('sup' || (1 + g % 200))::uuid, current_date - (g % 730), (ARRAY['open','closed'])[1 + g % 2], '[]'::jsonb, 100, 0,
		          now() - (g || ' minutes')::interval, now() - ((g % 730) || ' days')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		// what each company owed at the cut-over (Task 9): 3,000 openings a company, one in ten an advance paid,
		// one in ten settled; one difference per (company, supplier) and bills keyed by number, as the natural-key indexes require
		`INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days, open_paise, paid_paise, outstanding_paise,
		        import_id, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, CASE WHEN g % 10 = 1 THEN md5('sup' || g)::uuid ELSE md5('sup' || (1 + g % 200))::uuid END, CASE WHEN g % 10 = 1 THEN 'difference' ELSE 'bill' END,
		          CASE WHEN g % 10 = 1 THEN '' ELSE 'OLD' || g END, current_date - 120 + (g % 90), current_date - 90 + (g % 90), 30,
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
	var tid, sup, item, grn string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pk0')::uuid::text, md5('sup5')::uuid::text, md5('item5')::uuid::text, md5('grn5')::uuid::text`).Scan(&tid, &sup, &item, &grn))
	// GOR-M9: a broad search names as many suppliers as it may (query.MaxSearchSuppliers, 50), all of the
	// company's with documents: the lists must still read through the (tenant, supplier) indexes
	var broad []string
	require.NoError(t, owner.QueryRow(ctx, `SELECT array_agg(md5('sup' || (1 + 5 * k))::uuid::text ORDER BY k) FROM generate_series(0, 49) k`).Scan(&broad))
	require.Len(t, broad, 50)
	farFuture := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	maxID := "ffffffff-ffff-ffff-ffff-ffffffffffff"

	keyset := func(extra map[string]any) map[string]any {
		m := map[string]any{"tenant_id": tid, "cursor_created_at": farFuture, "cursor_id": maxID, "row_limit": 51,
			// no search (`q`): the lists' two search terms at their neutral values
			"restrict_suppliers": false, "supplier_ids": []string{}, "restrict_ids": false, "ids": []string{}}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	for _, tc := range []struct {
		file, name  string
		named       map[string]any
		want        []string // the index a custom plan reads
		wantGeneric []string // the index a generic plan reads, when the catch-all term makes it another one
	}{
		{"sql/suppliers.sql", "ListSuppliersPage", keyset(map[string]any{"active_filter": "", "kind": "", "missing": ""}), []string{"idx_purchase_suppliers_tenant_created"}, nil},
		{"sql/materials.sql", "ListMaterialsPage", keyset(map[string]any{"active_filter": ""}), []string{"idx_purchase_materials_tenant_created"}, nil},
		{"sql/purchase_orders.sql", "ListPurchaseOrdersPage", keyset(map[string]any{"states": []string{}}), []string{"idx_purchase_po_tenant_created"}, nil},
		{"sql/purchase_orders.sql", "ListPurchaseOrdersPage", keyset(map[string]any{"states": []string{"received"}, "supplier_id": sup}),
			[]string{"idx_purchase_po_tenant_supplier_created"}, []string{"idx_purchase_po_tenant_created"}},
		{"sql/purchase_orders.sql", "ListAwaitingOrdersPage", keyset(nil), []string{"idx_purchase_po_awaiting_created"}, nil},
		{"sql/goods_receipts.sql", "ListGoodsReceiptsPage", keyset(nil), []string{"idx_purchase_grn_tenant_created"}, nil},
		{"sql/goods_receipts.sql", "ListGoodsReceiptsToBillPage", keyset(nil), []string{"idx_purchase_grn_to_bill"}, nil},
		{"sql/bills.sql", "ListBillsPage", keyset(nil), []string{"idx_purchase_bills_tenant_created"}, nil},
		{"sql/payments.sql", "ListSupplierPaymentsPage", keyset(nil), []string{"idx_purchase_payments_tenant_created"}, nil},
		{"sql/payments.sql", "ListDebitNotesPage", keyset(nil), []string{"idx_purchase_dn_tenant_created"}, nil},
		{"sql/jobwork.sql", "ListJobworkChallansPage", keyset(map[string]any{"open_only": false}), []string{"idx_purchase_jw_tenant_created"}, nil},
		{"sql/bills.sql", "ListPayablesPage", map[string]any{"tenant_id": tid, "today": time.Now().UTC(), "cursor_due_on": time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC),
			"cursor_id": "00000000-0000-0000-0000-000000000000", "row_limit": 51, "missing_bill_number": false},
			// each arm walks its own payables index to the page: the bills and the opening payables (Task 9)
			[]string{"idx_purchase_bills_payables", "idx_purchase_opening_payables_payables"}, nil},
		// ?missing=bill_number (lane OA round 1): only the opening arm reads, through its payables index
		{"sql/bills.sql", "ListPayablesPage", map[string]any{"tenant_id": tid, "today": time.Now().UTC(), "cursor_due_on": time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC),
			"cursor_id": "00000000-0000-0000-0000-000000000000", "row_limit": 51, "missing_bill_number": true},
			[]string{"idx_purchase_opening_payables_payables"}, []string{"idx_purchase_bills_payables", "idx_purchase_opening_payables_payables"}},
		// PUR-M13: the supplier-filtered lists, the payables of a supplier and of a bucket, and the module's other reads
		{"sql/goods_receipts.sql", "ListGoodsReceiptsPage", keyset(map[string]any{"supplier_id": sup}),
			[]string{"idx_purchase_grn_tenant_supplier_created"}, []string{"idx_purchase_grn_tenant_created"}},
		// a supplier's open receipts: its own (tenant, supplier) index under a custom plan, the open-receipts index generic
		{"sql/goods_receipts.sql", "ListGoodsReceiptsToBillPage", keyset(map[string]any{"supplier_id": sup}),
			[]string{"idx_purchase_grn_tenant_supplier_created"}, []string{"idx_purchase_grn_to_bill"}},
		// a supplier's bills: its (tenant, supplier) page index under a custom plan, walked to the page (the
		// bills' unique key no longer leads with the supplier: migration 20261214400002)
		{"sql/bills.sql", "ListBillsPage", keyset(map[string]any{"supplier_id": sup}),
			[]string{"idx_purchase_bills_tenant_supplier_created"}, []string{"idx_purchase_bills_tenant_created"}},
		{"sql/payments.sql", "ListSupplierPaymentsPage", keyset(map[string]any{"supplier_id": sup}),
			[]string{"idx_purchase_payments_tenant_supplier_created"}, []string{"idx_purchase_payments_tenant_created"}},
		{"sql/payments.sql", "ListDebitNotesPage", keyset(map[string]any{"supplier_id": sup}),
			[]string{"idx_purchase_dn_tenant_supplier_created"}, []string{"idx_purchase_dn_tenant_created"}},
		{"sql/bills.sql", "ListPayablesPage", map[string]any{"tenant_id": tid, "today": time.Now().UTC(), "supplier_id": sup, "min_days_past_due": 1, "max_days_past_due": 15,
			"cursor_due_on": time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC), "cursor_id": "00000000-0000-0000-0000-000000000000", "row_limit": 51, "missing_bill_number": false},
			[]string{"idx_purchase_bills_tenant_supplier_created", "idx_purchase_opening_payables_supplier"},
			[]string{"idx_purchase_bills_payables", "idx_purchase_opening_payables_payables"}},
		{"sql/bills.sql", "SupplierStatement", keyset(map[string]any{"supplier_id": sup}),
			[]string{"idx_purchase_bills_tenant_supplier_created", "idx_purchase_dn_tenant_supplier_created", "idx_purchase_opening_payables_supplier", "idx_purchase_payments_tenant_supplier_created"},
			[]string{"idx_purchase_bills_tenant_supplier_created", "idx_purchase_dn_tenant_supplier_created", "idx_purchase_opening_payables_supplier", "idx_purchase_payments_tenant_supplier_created"}},
		{"sql/jobwork.sql", "Itc04Sent", map[string]any{"tenant_id": tid, "from_date": time.Now().UTC().AddDate(0, -1, 0), "to_date": time.Now().UTC(), "row_limit": 10001},
			[]string{"idx_purchase_jw_tenant_date"}, nil},
		{"sql/jobwork.sql", "Itc04ReceivedRows", map[string]any{"tenant_id": tid, "from_date": time.Now().UTC().AddDate(0, -1, 0), "to_date": time.Now().UTC(), "row_limit": 10001},
			[]string{"idx_purchase_jw_tenant_updated"}, nil},
		// PUR-I21: the reorder suggestions probe the receipts' lines per item (the item's few receipts, never the
		// company's receipt history)
		{"sql/summary.sql", "LastPurchasesOfItems", map[string]any{"tenant_id": tid, "kind": "product", "item_ids": []string{item}},
			[]string{"item_last_purchases_pkey"}, nil},
		// the bills of a receipt (the receipt's detail): the link table by its key, each bill by its own; never the
		// company's bills (the jsonb probe it replaces could not use its GIN index under row-level security)
		{"sql/bills.sql", "BillsOfReceipt", map[string]any{"tenant_id": tid, "grn_id": grn, "row_limit": 50},
			[]string{"bill_receipts_pkey", "bills_pkey"}, nil},
		// PUR-I24: the search box. A supplier name is an index range over name_key (RLS lets plain comparisons
		// use an index); the named suppliers' documents then come through each list's (tenant, supplier) index
		// under a custom plan; a document number is its (tenant, number) key.
		{"sql/suppliers.sql", "SearchSupplierIDsByName", map[string]any{"tenant_id": tid, "name_prefix": "supplier 12", "row_limit": 51},
			[]string{"idx_purchase_suppliers_tenant_name_key"}, nil},
		{"sql/suppliers.sql", "ListSuppliersPage", keyset(map[string]any{"active_filter": "", "kind": "", "missing": "", "restrict_ids": true, "ids": []string{sup}}),
			// the named suppliers by primary key (drivingIndexes leaves suppliers_pkey out) under a custom plan
			[]string{}, []string{"idx_purchase_suppliers_tenant_created"}},
		{"sql/purchase_orders.sql", "ListPurchaseOrdersPage", keyset(map[string]any{"states": []string{}, "restrict_suppliers": true, "supplier_ids": []string{sup}}),
			[]string{"idx_purchase_po_tenant_supplier_created"}, []string{"idx_purchase_po_tenant_created"}},
		{"sql/purchase_orders.sql", "ListPurchaseOrdersPage", keyset(map[string]any{"states": []string{}, "number_seq": 4242}),
			[]string{"purchase_orders_tenant_id_number_seq_key"}, []string{"idx_purchase_po_tenant_created"}},
		{"sql/goods_receipts.sql", "ListGoodsReceiptsPage", keyset(map[string]any{"restrict_suppliers": true, "supplier_ids": []string{sup}}),
			[]string{"idx_purchase_grn_tenant_supplier_created"}, []string{"idx_purchase_grn_tenant_created"}},
		{"sql/goods_receipts.sql", "ListGoodsReceiptsPage", keyset(map[string]any{"number_seq": 4242}),
			[]string{"goods_receipts_tenant_id_number_seq_key"}, []string{"idx_purchase_grn_tenant_created"}},
		{"sql/bills.sql", "ListBillsPage", keyset(map[string]any{"restrict_suppliers": true, "supplier_ids": []string{sup}}),
			[]string{"idx_purchase_bills_tenant_supplier_created"}, []string{"idx_purchase_bills_tenant_created"}},
		{"sql/bills.sql", "ListBillsPage", keyset(map[string]any{"number_seq": 4242}),
			[]string{"bills_tenant_id_number_seq_key"}, []string{"idx_purchase_bills_tenant_created"}},
		{"sql/payments.sql", "ListDebitNotesPage", keyset(map[string]any{"restrict_suppliers": true, "supplier_ids": []string{sup}}),
			[]string{"idx_purchase_dn_tenant_supplier_created"}, []string{"idx_purchase_dn_tenant_created"}},
		{"sql/jobwork.sql", "ListJobworkChallansPage", keyset(map[string]any{"open_only": false, "number_seq": 4242}),
			[]string{"jobwork_challans_tenant_id_number_seq_key"}, []string{"idx_purchase_jw_tenant_created"}},
		// GOR-M9: the search at its cap (query.MaxSearchSuppliers = 50 suppliers, here every supplier of the
		// company that has documents) and the lists the search gates did not cover yet. With that many of the
		// company's suppliers named, the planner walks the list's newest-first index and stops at the page
		// (the named suppliers hold most of the rows), under a custom and a generic plan alike; a narrow
		// search goes through the (tenant, supplier) index (the one-supplier cases above). Never a Seq Scan.
		{"sql/purchase_orders.sql", "ListPurchaseOrdersPage", keyset(map[string]any{"states": []string{}, "restrict_suppliers": true, "supplier_ids": broad}),
			[]string{"idx_purchase_po_tenant_created"}, nil},
		{"sql/goods_receipts.sql", "ListGoodsReceiptsPage", keyset(map[string]any{"restrict_suppliers": true, "supplier_ids": broad}),
			[]string{"idx_purchase_grn_tenant_created"}, nil},
		{"sql/bills.sql", "ListBillsPage", keyset(map[string]any{"restrict_suppliers": true, "supplier_ids": broad}),
			[]string{"idx_purchase_bills_tenant_created"}, nil},
		{"sql/payments.sql", "ListDebitNotesPage", keyset(map[string]any{"restrict_suppliers": true, "supplier_ids": broad}),
			[]string{"idx_purchase_dn_tenant_created"}, nil},
		{"sql/payments.sql", "ListDebitNotesPage", keyset(map[string]any{"number_seq": 4242}),
			[]string{"debit_notes_tenant_id_number_seq_key"}, []string{"idx_purchase_dn_tenant_created"}},
		{"sql/purchase_orders.sql", "ListAwaitingOrdersPage", keyset(map[string]any{"restrict_suppliers": true, "supplier_ids": broad}),
			[]string{"idx_purchase_po_awaiting_created"}, nil},
		{"sql/purchase_orders.sql", "ListAwaitingOrdersPage", keyset(map[string]any{"number_seq": 4242}),
			[]string{"purchase_orders_tenant_id_number_seq_key"}, []string{"idx_purchase_po_awaiting_created"}},
		{"sql/goods_receipts.sql", "ListGoodsReceiptsToBillPage", keyset(map[string]any{"restrict_suppliers": true, "supplier_ids": broad}),
			[]string{"idx_purchase_grn_to_bill"}, nil},
		{"sql/goods_receipts.sql", "ListGoodsReceiptsToBillPage", keyset(map[string]any{"number_seq": 4242}),
			[]string{"goods_receipts_tenant_id_number_seq_key"}, []string{"idx_purchase_grn_to_bill"}},
		{"sql/jobwork.sql", "ListJobworkChallansPage", keyset(map[string]any{"open_only": false, "restrict_suppliers": true, "supplier_ids": broad}),
			[]string{"idx_purchase_jw_tenant_created"}, nil},
	} {
		st := pgtest.ShippedStatement(t, tc.file, tc.name)
		for mode, got := range planBoth(t, st, tid, st.Args(t, nil, tc.named)) {
			want := tc.want
			if mode == "generic" && tc.wantGeneric != nil {
				want = tc.wantGeneric
			}
			assert.Equal(t, want, drivingIndexes(got), "%s %s plan reads another index:\n%s", tc.name, mode, got)
			if walksToThePage(tc.name, tc.named) {
				// the open orders and the receipts to bill walk their partial index in the page's order and stop
				// at the page (lane ST): never a Sort of the slice, or of the named suppliers' history, they read
				pgtest.ParsePlan(t, got).Walk(func(n pgtest.PlanNode) {
					assert.NotContains(t, []string{"Sort", "Incremental Sort"}, n.NodeType, "%s %s plan sorts what it read:\n%s", tc.name, mode, got)
				})
			}
			for _, rel := range seqScanned(got) {
				// the supplier master joined for its name is tens of rows per company; nothing else may be scanned
				require.Equal(t, "suppliers", rel, "%s %s plan scans %s:\n%s", tc.name, mode, rel, got)
			}
		}
	}
}

// planBoth plans st with args in a tenant transaction of tid, as a custom and as a generic plan.
func planBoth(t *testing.T, st pgtest.Statement, tid string, args []any) map[string]string {
	t.Helper()
	ctx := t.Context()
	out := map[string]string{}
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
		"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
	} {
		dbtx, err := purchasePool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tid)
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		out[mode] = got
	}
	return out
}

var seqScanRE = regexp.MustCompile(`(?s)"Node Type": "Seq Scan",.*?"Relation Name": "(\w+)"`)

// seqScanned names the relations a plan scans sequentially.
func seqScanned(plan string) []string {
	var out []string
	for _, m := range seqScanRE.FindAllStringSubmatch(plan, -1) {
		out = append(out, m[1])
	}
	return out
}

// drivingIndexes is the indexes a plan reads, without the supplier master's primary key (the name lookup of the join).
func drivingIndexes(plan string) []string {
	out := []string{}
	for _, n := range pgtest.IndexNames(plan) {
		if n != "suppliers_pkey" {
			out = append(out, n)
		}
	}
	return out
}

// walksToThePage reports whether a case is a page of the open orders or of the receipts to bill that is not
// one document by its number: its plan walks the partial page index in order and stops at the page.
func walksToThePage(name string, named map[string]any) bool {
	_, byNumber := named["number_seq"]
	return (name == "ListAwaitingOrdersPage" || name == "ListGoodsReceiptsToBillPage") && !byNumber
}
