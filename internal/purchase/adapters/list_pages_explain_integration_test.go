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

	"github.com/leadkart/leadkart-go/internal/common/pagination"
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
//   - One supplier's documents, and a supplier search's, are walked a LIMIT 1 seek at a time down each
//     supplier's index (a recursive walk, at most a page of steps a supplier; fix round 1, C-1): the planner
//     prices one supplier's rows at its table frequency times the company's share, a few tens for a supplier
//     with pages of them, and chose to read them all and sort them; a LIMIT 1 seek walks at any estimate. The
//     only sort orders the walked keys (at most suppliers x page), and the page is read back by its keys.
//   - No read covers the company's or a supplier's whole history to answer one page, and nothing is read by
//     a sequential scan.
//
// Only the custom plan of a list is gated, the plan production runs: every list reader plans each call
// with its values (plan_cache_mode = force_custom_plan, pinned by TestPurchaseListReaders_PlanCustom), so
// no list read ever runs a generic plan. A generic plan prices the company at 1 / n_distinct(tenant_id), a
// few rows beside the tail, and then a bitmap read of the company and a sort costs a hair under the ordered
// walk (lane PL report): that is why the readers plan custom. The key probes beside the lists (the supplier
// ids of a name, the bills of a receipt, the items' last purchases) run under the plan cache, so they are
// gated under both plans.
//
// The seed (5 companies of 6,000 documents a table, 40 suppliers each with documents): company pk0 has a
// large supplier (supbig, half its documents: many pages), mid-size ones (sup26 and sup76, 150 documents a
// table: three pages) and a small one (supfew, 30 documents: under a page); a common order state
// (received) and a rare one (cancelled, 30 orders); and supnum, 600 open opening bills with their number and
// 3 without, due last: its unnumbered page is 3 rows past 600 that are not (fix round 1b).
//
// A seek or a walk reads only rows it keeps: every filter is a bound of its index (Index Cond) or the
// index's own predicate, never a Filter, so no read passes rows the page skips (fix rounds 1b, 1c). The
// master data lists (masterData) are exempt by the controller's ruling of round 1c.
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
		   FROM unnest(ARRAY['supbig', 'supfew', 'supnum']) n`,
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
		// supnum: 600 open opening bills with their number, then the 3 without, due after all of them
		`INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days, open_paise, paid_paise, outstanding_paise,
		        import_id, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk0')::uuid, md5('supnum')::uuid, 'bill', CASE WHEN g > 600 THEN '' ELSE 'NUM' || g END,
		          current_date - 700 + g, current_date - 670 + g, 30, 100, 0, 100,
		          md5('import0')::uuid, 0, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 603) g`,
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
	// seeks is a walk of a supplier index, each step a LIMIT 1 seek bounded by terms, and the page read back by
	// the document's key (pkey; "" when the walk carries its columns)
	seeks := func(index, pkey string, terms ...string) reads {
		r := reads{index: append([]string{tenant}, terms...)}
		if pkey != "" {
			r[pkey] = []string{"id = "}
		}
		return r
	}
	of := func(ids ...string) []string { return ids }
	const (
		poKey  = "purchase_orders_pkey"
		grnKey = "goods_receipts_pkey"
		billKy = "bills_pkey"
		payKey = "supplier_payments_pkey"
		dnKey  = "debit_notes_pkey"
		jwKey  = "jobwork_challans_pkey"
	)
	cases := []listCase{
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
		{"an order by its number", "sql/purchase_orders.sql", "ListPurchaseOrdersPage", page(map[string]any{"number_seq": 4240}), reads{"purchase_orders_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"orders awaiting goods", "sql/purchase_orders.sql", "ListAwaitingOrdersPage", page(nil), reads{"idx_purchase_po_awaiting_created": {tenant, keyset}}, walk},
		{"an order awaiting goods by its number", "sql/purchase_orders.sql", "ListAwaitingOrdersPage", page(map[string]any{"number_seq": 4240}), reads{"purchase_orders_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"receipts", "sql/goods_receipts.sql", "ListGoodsReceiptsPage", page(nil), reads{"idx_purchase_grn_tenant_created": {tenant, keyset}}, walk},
		{"a receipt by its number", "sql/goods_receipts.sql", "ListGoodsReceiptsPage", page(map[string]any{"number_seq": 4240}), reads{"goods_receipts_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"receipts to bill", "sql/goods_receipts.sql", "ListGoodsReceiptsToBillPage", page(nil), reads{"idx_purchase_grn_received_to_bill": {tenant, keyset}}, walk},
		{"a receipt to bill by its number", "sql/goods_receipts.sql", "ListGoodsReceiptsToBillPage", page(map[string]any{"number_seq": 4240}), reads{"goods_receipts_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"bills", "sql/bills.sql", "ListBillsPage", page(nil), reads{"idx_purchase_bills_tenant_created": {tenant, keyset}}, walk},
		{"a bill by its number", "sql/bills.sql", "ListBillsPage", page(map[string]any{"number_seq": 4240}), reads{"bills_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"payments", "sql/payments.sql", "ListSupplierPaymentsPage", page(nil), reads{"idx_purchase_payments_tenant_created": {tenant, keyset}}, walk},
		{"debit notes", "sql/payments.sql", "ListDebitNotesPage", page(nil), reads{"idx_purchase_dn_tenant_created": {tenant, keyset}}, walk},
		{"a debit note by its number", "sql/payments.sql", "ListDebitNotesPage", page(map[string]any{"number_seq": 4240}), reads{"debit_notes_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},
		{"challans", "sql/jobwork.sql", "ListJobworkChallansPage", page(map[string]any{"open_only": false}), reads{"idx_purchase_jw_tenant_created": {tenant, keyset}}, walk},
		{"open challans", "sql/jobwork.sql", "ListJobworkChallansPage", page(map[string]any{"open_only": true}), reads{"idx_purchase_jw_open_created": {tenant, keyset}}, walk},
		{"a challan by its number", "sql/jobwork.sql", "ListJobworkChallansPage", page(map[string]any{"open_only": false, "number_seq": 4240}), reads{"jobwork_challans_tenant_id_number_seq_key": {tenant, byNumber}}, bounded},

		// each arm walks its own payables index to the page; the two pages merge in due-date order
		{"payables", "sql/bills.sql", "ListPayablesPage", payables(nil),
			reads{"idx_purchase_bills_payables": {tenant, dueAfter}, "idx_purchase_opening_payables_payables": {tenant, dueAfter}}, walk},
		// an ageing bucket is a due-date range of the payables index, not a filter over every open payable
		{"payables 1 to 15 days past due", "sql/bills.sql", "ListPayablesPage", payables(map[string]any{"min_days_past_due": 1, "max_days_past_due": 15}),
			reads{"idx_purchase_bills_payables": {tenant, "due_on >= ", "due_on <= ", dueAfter}, "idx_purchase_opening_payables_payables": {tenant, "due_on >= ", "due_on <= ", dueAfter}}, walk},
		// ?missing=bill_number: only the opening arm reads, through the partial index of the unnumbered bills
		{"opening bills without a number", "sql/bills.sql", "ListPayablesPage", payables(map[string]any{"missing_bill_number": true}),
			reads{"idx_purchase_opening_payables_unnumbered": {tenant, dueAfter}}, walk},

		// a broad supplier search (50 suppliers) walks each one a seek at a time; with a state or open only, each
		// one's index of that state
		{"orders of a broad search", "sql/purchase_orders.sql", "ListPurchaseOrdersPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), seeks("idx_purchase_po_tenant_supplier_created", poKey, bySup, keyset), seek},
		{"orders of a broad search in a state", "sql/purchase_orders.sql", "ListPurchaseOrdersPageOfSuppliers", page(map[string]any{"state": "received", "supplier_ids": broad}), seeks("idx_purchase_po_tenant_supplier_state_created", poKey, bySup, "state = ", keyset), seek},
		{"orders awaiting goods of a broad search", "sql/purchase_orders.sql", "ListAwaitingOrdersPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), seeks("idx_purchase_po_supplier_awaiting", poKey, bySup, keyset), seek},
		{"receipts of a broad search", "sql/goods_receipts.sql", "ListGoodsReceiptsPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), seeks("idx_purchase_grn_tenant_supplier_created", grnKey, bySup, keyset), seek},
		{"receipts to bill of a broad search", "sql/goods_receipts.sql", "ListGoodsReceiptsToBillPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), seeks("idx_purchase_grn_supplier_received_to_bill", grnKey, bySup, keyset), seek},
		{"bills of a broad search", "sql/bills.sql", "ListBillsPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), seeks("idx_purchase_bills_tenant_supplier_created", billKy, bySup, keyset), seek},
		{"debit notes of a broad search", "sql/payments.sql", "ListDebitNotesPageOfSuppliers", page(map[string]any{"supplier_ids": broad}), seeks("idx_purchase_dn_tenant_supplier_created", dnKey, bySup, keyset), seek},
		{"challans of a broad search", "sql/jobwork.sql", "ListJobworkChallansPageOfSuppliers", page(map[string]any{"open_only": false, "supplier_ids": broad}), seeks("idx_purchase_jw_tenant_worker_created", jwKey, byWorker, keyset), seek},
		{"open challans of a broad search", "sql/jobwork.sql", "ListJobworkChallansPageOfSuppliers", page(map[string]any{"open_only": true, "supplier_ids": broad}), seeks("idx_purchase_jw_worker_open_created", jwKey, byWorker, keyset), seek},

		// ITC-04: an export of one period, bounded by its dates; its rows are the challans' lines, sorted
		{"ITC-04 goods sent", "sql/jobwork.sql", "Itc04Sent", map[string]any{"tenant_id": tid, "from_date": today.AddDate(0, -1, 0), "to_date": today, "row_limit": 10001},
			reads{"idx_purchase_jw_tenant_date": {tenant, "challan_date >= ", "challan_date <= "}}, bounded},
		{"ITC-04 goods received", "sql/jobwork.sql", "Itc04ReceivedRows", map[string]any{"tenant_id": tid, "from_date": today.AddDate(0, -1, 0), "to_date": today, "row_limit": 10001},
			reads{"idx_purchase_jw_tenant_updated": {tenant, "updated_at >= "}}, bounded},
	}
	// one supplier's documents, of every size (fix round 1, C-1): supbig (many pages), sup26 and sup76 (150
	// documents a table, three pages, which the planner estimates at a few tens of rows), supfew (under a
	// page); each is walked a LIMIT 1 seek at a time, whatever its estimate
	var mid26, mid76, num string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('sup26')::uuid::text, md5('sup76')::uuid::text, md5('supnum')::uuid::text`).Scan(&mid26, &mid76, &num))
	// ?missing=bill_number of one supplier (fix round 1b): the opening walk seeks the supplier's unnumbered
	// bills by their own partial index, never past its numbered ones (supnum: 600 of them before its 3);
	// the bills arm reads nothing
	unnumbered := reads{"idx_purchase_opening_payables_supplier_unnumbered": {tenant, bySup, dueAfter}}
	cases = append(cases, listCase{"payables without a bill number of supnum", "sql/bills.sql", "ListPayablesPageOfSupplier",
		payables(map[string]any{"supplier_id": num, "missing_bill_number": true}), unnumbered, seek})
	for _, sup := range []struct{ name, id string }{{"large supbig", big}, {"mid-size sup26", mid26}, {"mid-size sup76", mid76}, {"small supfew", few}} {
		cases = append(cases,
			listCase{"payables without a bill number of the " + sup.name, "sql/bills.sql", "ListPayablesPageOfSupplier",
				payables(map[string]any{"supplier_id": sup.id, "missing_bill_number": true}), unnumbered, seek},
			listCase{"orders of the " + sup.name, "sql/purchase_orders.sql", "ListPurchaseOrdersPageOfSuppliers", page(map[string]any{"supplier_ids": of(sup.id)}), seeks("idx_purchase_po_tenant_supplier_created", poKey, bySup, keyset), seek},
			listCase{"orders in a state of the " + sup.name, "sql/purchase_orders.sql", "ListPurchaseOrdersPageOfSuppliers", page(map[string]any{"state": "received", "supplier_ids": of(sup.id)}), seeks("idx_purchase_po_tenant_supplier_state_created", poKey, bySup, "state = ", keyset), seek},
			listCase{"orders awaiting goods of the " + sup.name, "sql/purchase_orders.sql", "ListAwaitingOrdersPageOfSuppliers", page(map[string]any{"supplier_ids": of(sup.id)}), seeks("idx_purchase_po_supplier_awaiting", poKey, bySup, keyset), seek},
			listCase{"receipts of the " + sup.name, "sql/goods_receipts.sql", "ListGoodsReceiptsPageOfSuppliers", page(map[string]any{"supplier_ids": of(sup.id)}), seeks("idx_purchase_grn_tenant_supplier_created", grnKey, bySup, keyset), seek},
			listCase{"receipts to bill of the " + sup.name, "sql/goods_receipts.sql", "ListGoodsReceiptsToBillPageOfSuppliers", page(map[string]any{"supplier_ids": of(sup.id)}), seeks("idx_purchase_grn_supplier_received_to_bill", grnKey, bySup, keyset), seek},
			listCase{"bills of the " + sup.name, "sql/bills.sql", "ListBillsPageOfSuppliers", page(map[string]any{"supplier_ids": of(sup.id)}), seeks("idx_purchase_bills_tenant_supplier_created", billKy, bySup, keyset), seek},
			listCase{"payments of the " + sup.name, "sql/payments.sql", "ListSupplierPaymentsPageOfSuppliers", page(map[string]any{"supplier_ids": of(sup.id)}), seeks("idx_purchase_payments_tenant_supplier_created", payKey, bySup, keyset), seek},
			listCase{"debit notes of the " + sup.name, "sql/payments.sql", "ListDebitNotesPageOfSuppliers", page(map[string]any{"supplier_ids": of(sup.id)}), seeks("idx_purchase_dn_tenant_supplier_created", dnKey, bySup, keyset), seek},
			listCase{"challans of the " + sup.name, "sql/jobwork.sql", "ListJobworkChallansPageOfSuppliers", page(map[string]any{"open_only": false, "supplier_ids": of(sup.id)}), seeks("idx_purchase_jw_tenant_worker_created", jwKey, byWorker, keyset), seek},
			listCase{"open challans of the " + sup.name, "sql/jobwork.sql", "ListJobworkChallansPageOfSuppliers", page(map[string]any{"open_only": true, "supplier_ids": of(sup.id)}), seeks("idx_purchase_jw_worker_open_created", jwKey, byWorker, keyset), seek},
			listCase{"payables of the " + sup.name, "sql/bills.sql", "ListPayablesPageOfSupplier", payables(map[string]any{"supplier_id": sup.id}),
				reads{"idx_purchase_bills_supplier_payables": {tenant, bySup, dueAfter}, "idx_purchase_opening_payables_supplier_payables": {tenant, bySup, dueAfter}}, seek},
			listCase{"payables 1 to 15 days past due of the " + sup.name, "sql/bills.sql", "ListPayablesPageOfSupplier", payables(map[string]any{"supplier_id": sup.id, "min_days_past_due": 1, "max_days_past_due": 15}),
				reads{"idx_purchase_bills_supplier_payables": {tenant, bySup, "due_on >= ", "due_on <= ", dueAfter}, "idx_purchase_opening_payables_supplier_payables": {tenant, bySup, "due_on >= ", "due_on <= ", dueAfter}}, seek},
			// a supplier's ledger: each of its four documents walked a seek at a time, the four walks merged
			listCase{"the statement of the " + sup.name, "sql/bills.sql", "SupplierStatement", page(map[string]any{"supplier_id": sup.id}),
				reads{"idx_purchase_bills_tenant_supplier_created": {tenant, bySup, keyset}, "idx_purchase_payments_tenant_supplier_created": {tenant, bySup, keyset},
					"idx_purchase_dn_supplier_statement": {tenant, bySup, keyset}, "idx_purchase_opening_payables_supplier": {tenant, bySup, keyset}}, seek},
		)
	}
	for _, tc := range cases {
		requirePage(t, tc, planOf(t, tc, tid, false))
	}
	// the key probes beside the lists run under the plan cache (Reader.read): gated under both plans
	cached := []listCase{
		// the reorder suggestions probe the items' last purchases; the bills of a receipt probe the link and each bill
		{"last purchases of items", "sql/summary.sql", "LastPurchasesOfItems", map[string]any{"tenant_id": tid, "kind": "product", "item_ids": []string{item}},
			reads{"item_last_purchases_pkey": {tenant}}, bounded},
		{"bills of a receipt", "sql/bills.sql", "BillsOfReceipt", map[string]any{"tenant_id": tid, "grn_id": grn, "row_limit": 50},
			reads{"bill_receipts_pkey": {tenant, "goods_receipt_id = "}, "bills_pkey": {"id = "}}, bounded},
		{"supplier ids by name", "sql/suppliers.sql", "SearchSupplierIDsByName", map[string]any{"tenant_id": tid, "name_prefix": "supplier 12", "row_limit": 51},
			reads{"idx_purchase_suppliers_tenant_name_key": {tenant, "name_key >= "}}, walk},
	}
	for _, tc := range cached {
		requirePage(t, tc, planOf(t, tc, tid, false))
		generic := tc
		generic.name += " (generic plan)"
		requirePage(t, generic, planOf(t, tc, tid, true))
	}
}

// planOf plans the case's shipped statement in a transaction of the company, custom or generic.
func planOf(t *testing.T, tc listCase, tid string, generic bool) string {
	t.Helper()
	ctx := t.Context()
	st := pgtest.ShippedStatement(t, tc.file, tc.stmt)
	if slices.Contains(namesItsSupplier, tc.stmt) {
		// each page row carries its supplier's name: one probe of the supplier's key a row, after the page
		tc.reads["suppliers_pkey"] = []string{"id = "}
	}
	dbtx, err := purchasePool(t).Begin(ctx)
	require.NoError(t, err)
	rlstest.SetSessionTenant(t, ctx, dbtx, tid)
	plan := st.Plan
	if generic {
		plan = st.GenericPlan
	}
	got, err := plan(ctx, dbtx, st.Args(t, nil, tc.named)...)
	require.NoError(t, dbtx.Rollback(ctx))
	require.NoError(t, err)
	return got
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
	// seek: a recursive walk (at most a page of steps a supplier: "n < 51") whose every read of a supplier
	// index is a LIMIT 1 seek (an Index Scan or Index Only Scan under a Limit); the only sorts order the
	// walked keys (over CTE Scans), and the page is read back by its keys (a _pkey probe).
	seek
)

type listCase struct {
	name, file, stmt string
	named            map[string]any
	reads            reads
	shape            shape
}

// requirePage holds a plan to its case: the indexes read (exactly), each read's bound, no sequential scan,
// and the sorts its shape allows.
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
	var visit func(n, parent pgtest.PlanNode)
	visit = func(n, parent pgtest.PlanNode) {
		switch {
		case n.NodeType == "Seq Scan":
			t.Errorf("%s (%s) scans %s:\n%s", tc.name, tc.stmt, n.Relation, plan)
		case strings.HasSuffix(n.NodeType, "Sort") && !sortsNothing(n) && (tc.shape != seek || !sortsTheWalk(n)):
			sorts++
		}
		if bound, ok := tc.reads[n.IndexName]; n.IndexName != "" && ok {
			for _, term := range bound {
				if !strings.Contains(n.IndexCond, term) {
					t.Errorf("%s (%s) reads %s without %q in its Index Cond %q:\n%s", tc.name, tc.stmt, n.IndexName, term, n.IndexCond, plan)
				}
			}
			if tc.shape != bounded && n.NodeType != "Index Scan" && n.NodeType != "Index Only Scan" {
				t.Errorf("%s (%s) reads %s by %s, not a walk in page order:\n%s", tc.name, tc.stmt, n.IndexName, n.NodeType, plan)
			}
			if tc.shape == seek && !strings.HasSuffix(n.IndexName, "_pkey") && parent.NodeType != "Limit" {
				t.Errorf("%s (%s) reads %s under a %s, not a LIMIT 1 seek:\n%s", tc.name, tc.stmt, n.IndexName, parent.NodeType, plan)
			}
			if (tc.shape == seek || tc.shape == walk) && !slices.Contains(masterData, tc.stmt) && strings.Replace(n.Filter, tenantPolicy, "", 1) != "" {
				t.Errorf("%s (%s) reads %s past rows it drops (Filter %q): the read is bounded by the history, not the page:\n%s",
					tc.name, tc.stmt, n.IndexName, n.Filter, plan)
			}
		}
		for _, c := range n.Plans {
			visit(c, n)
		}
	}
	visit(pgtest.ParsePlan(t, plan), pgtest.PlanNode{})
	if sorts > 0 && tc.shape != bounded {
		t.Errorf("%s (%s) sorts what it read instead of walking to the page:\n%s", tc.name, tc.stmt, plan)
	}
	if tc.shape == seek && (!strings.Contains(plan, `"Recursive Union"`) || !strings.Contains(plan, "n < 51)")) {
		t.Errorf("%s (%s) is not a recursive walk of at most a page of steps:\n%s", tc.name, tc.stmt, plan)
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
	"ListBillsPage", "ListBillsPageOfSuppliers", "ListSupplierPaymentsPage", "ListSupplierPaymentsPageOfSuppliers",
	"ListDebitNotesPage", "ListDebitNotesPageOfSuppliers", "ListJobworkChallansPage", "ListJobworkChallansPageOfSuppliers",
	"ListPayablesPage", "ListPayablesPageOfSupplier", "Itc04Sent", "Itc04ReceivedRows", "LastPurchasesOfItems",
}

// tenantPolicy is the row-level security policy's check, a Filter on every read of a purchase table: it
// drops no row of a read already bounded by tenant_id = the tenant (the transaction's app.tenant_id).
const tenantPolicy = "((tenant_id = (NULLIF(current_setting('app.tenant_id'::text, true), ''::text))::uuid) OR " +
	"(COALESCE(NULLIF(current_setting('app.is_platform'::text, true), ''::text), 'false'::text))::boolean)"

// masterData are the lists of master data, whose filters (inactive, a kind, a gap) may stay Filters on the
// walk: the read is bounded by the company's suppliers, never by its documents' history, and the pickers read
// that list whole (controller ruling, lane PL round 1c).
var masterData = []string{"ListSuppliersPage"}

// sortsNothing is a sort over a branch the plan proved empty (a Result whose one-time filter is false): the
// payables arm of the bills when the page asks for the opening bills without a number.
func sortsNothing(n pgtest.PlanNode) bool {
	return len(n.Plans) == 1 && n.Plans[0].NodeType == "Result" && n.Plans[0].OneTimeFilter == "false"
}

// sortsTheWalk is a sort of what a recursive walk found: every input it reads, past the plans of the CTEs
// it starts (InitPlan), is a CTE Scan, so it orders at most the walked keys (suppliers x page), never an
// index's or a table's rows.
func sortsTheWalk(n pgtest.PlanNode) bool {
	inputs := 0
	only := true
	var leaves func(m pgtest.PlanNode)
	leaves = func(m pgtest.PlanNode) {
		kids := 0
		for _, c := range m.Plans {
			if c.Parent == "InitPlan" || c.Parent == "SubPlan" {
				continue
			}
			kids++
			leaves(c)
		}
		if kids == 0 {
			inputs++
			only = only && m.NodeType == "CTE Scan"
		}
	}
	leaves(n)
	return inputs > 0 && only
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
		"payments of a supplier": func(ctx context.Context) error {
			_, err := adapters.PaymentReader{Reader: base}.ListPage(ctx, tid, uuid.NewString(), page)
			return err
		},
		"payables of a supplier": func(ctx context.Context) error {
			_, err := adapters.BillReader{Reader: base}.Payables(ctx, tid, query.PayablesFilter{Today: time.Now(), Supplier: uuid.NewString()}, page)
			return err
		},
		"bills of a supplier": func(ctx context.Context) error {
			_, err := adapters.BillReader{Reader: base}.ListPage(ctx, tid, uuid.NewString(), page)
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
				tx, ok := pg.TxFromContext(ctx)
				require.True(t, ok, "the read runs inside the tenant transaction")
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

// TestPurchaseSupplierPages_ReadEveryDocumentOnce pins what the supplier walks answer (fix round 1, C-1): one
// supplier's bills, a search's two suppliers' bills, one supplier's payables (bills and openings by due
// date) and one job worker's open challans, paged small across many pages, are exactly the documents the
// owner reads in page order (created_at ties broken by id), each once; a number searched inside a supplier's
// list is that supplier's document or nothing.
func TestPurchaseSupplierPages_ReadEveryDocumentOnce(t *testing.T) {
	ctx := t.Context()
	pool := purchasePool(t)
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	var seeded []pgtest.Rows
	for _, table := range []string{"bills", "opening_payables", "jobwork_challans", "suppliers"} {
		seeded = append(seeded, pgtest.Rows{Table: "purchase." + table, Where: `tenant_id = md5('pw0')::uuid`})
	}
	sharedPG.GiveBack(t, seeded...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// three suppliers; document g is supplier g % 3's, two documents a minute (created_at ties)
	const sup = `md5('pw' || (g % 3))::uuid`
	for _, s := range []string{
		`INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
		   SELECT md5('pw' || g)::uuid, md5('pw0')::uuid, 'Walk ' || g, 'other', '29', true, 0, now(), now(), gen_random_uuid() FROM generate_series(0, 2) g`,
		`INSERT INTO purchase.bills (id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review, supplier_state, company_state,
		        lines, taxable_paise, cgst_paise, sgst_paise, igst_paise, total_paise, paid_paise, debited_paise, outstanding_paise, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pw0')::uuid, g, ` + sup + `, 'W' || g, 'W' || g, '2026-27', current_date, current_date + (g % 17), 'ok', '29', '29',
		          '[]'::jsonb, 100, 0, 0, 0, 100, CASE WHEN g % 4 = 0 THEN 100 ELSE 0 END, 0, CASE WHEN g % 4 = 0 THEN 0 ELSE 100 END, 0,
		          now() - ((g / 2) || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 150) g`,
		`INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days, open_paise, paid_paise, outstanding_paise,
		        import_id, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pw0')::uuid, ` + sup + `, 'bill', 'OLD' || g, current_date - 30, current_date + (g % 13) - 5, 30, 100, CASE WHEN g % 5 = 0 THEN 100 ELSE 0 END,
		          CASE WHEN g % 5 = 0 THEN 0 ELSE 100 END, md5('pwimport')::uuid, 0, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 90) g`,
		`INSERT INTO purchase.jobwork_challans (id, tenant_id, number_seq, job_worker_id, challan_date, state, lines, total_value_paise, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pw0')::uuid, g, ` + sup + `, current_date, (ARRAY['open','closed'])[1 + g % 2], '[]'::jsonb, 100, 0,
		          now() - ((g / 2) || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 150) g`,
	} {
		_, err = owner.Exec(ctx, s)
		require.NoError(t, err)
	}
	var tidS, a, b, c string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pw0')::uuid::text, md5('pw0')::uuid::text, md5('pw1')::uuid::text, md5('pw2')::uuid::text`).Scan(&tidS, &a, &b, &c))
	tid := tenant.ID(tidS)
	want := func(q string, args ...any) []string {
		t.Helper()
		rows, qerr := owner.Query(ctx, q, args...)
		require.NoError(t, qerr)
		ids, qerr := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, qerr)
		return ids
	}
	base := adapters.NewReader(pool, pg.NewTransactor(pool))
	bills := func(supplier string, search query.Search) []string {
		return collectPages(t, func(p query.Page) (pagination.Page[query.BillRow], error) {
			p.Search = search
			return adapters.BillReader{Reader: base}.ListPage(ctx, tid, supplier, p)
		}, func(x query.BillRow) string { return x.ID })
	}
	const newest = ` ORDER BY created_at DESC, id DESC`
	require.Equal(t, want(`SELECT id::text FROM purchase.bills WHERE tenant_id = $1 AND supplier_id = $2`+newest, tidS, a), bills(a, query.Search{}), "one supplier's bills")
	require.Equal(t, want(`SELECT id::text FROM purchase.bills WHERE tenant_id = $1 AND supplier_id IN ($2, $3)`+newest, tidS, a, b),
		bills("", query.Search{Restricted: true, SupplierIDs: []string{a, b}}), "a search's two suppliers' bills")
	require.Equal(t, want(`SELECT id::text FROM purchase.bills WHERE tenant_id = $1 AND supplier_id = $2`+newest, tidS, b),
		bills(b, query.Search{Restricted: true, SupplierIDs: []string{a, b}}), "a search inside one supplier's list")
	require.Empty(t, bills(c, query.Search{Restricted: true, SupplierIDs: []string{a, b}}), "a search that did not name the listed supplier")
	// bill 7 is supplier 7 % 3 = 1's (b)
	require.Equal(t, want(`SELECT id::text FROM purchase.bills WHERE tenant_id = $1 AND number_seq = 7`, tidS), bills(b, query.Search{Number: 7}), "a number inside its supplier's list")
	require.Empty(t, bills(a, query.Search{Number: 7}), "a number inside another supplier's list")

	payables := collectPages(t, func(p query.Page) (pagination.Page[query.PayableRow], error) {
		return adapters.BillReader{Reader: base}.Payables(ctx, tid, query.PayablesFilter{Supplier: a, Today: time.Now()}, p)
	}, func(x query.PayableRow) string { return x.ID })
	require.Equal(t, want(`SELECT id::text FROM (
		    SELECT id, due_on FROM purchase.bills WHERE tenant_id = $1 AND supplier_id = $2 AND outstanding_paise > 0
		    UNION ALL
		    SELECT id, due_on FROM purchase.opening_payables WHERE tenant_id = $1 AND supplier_id = $2 AND outstanding_paise > 0) p
		  ORDER BY due_on, id`, tidS, a), payables, "one supplier's payables")

	challans := collectPages(t, func(p query.Page) (pagination.Page[query.ChallanRow], error) {
		return adapters.JobWorkReader{Reader: base}.ListPage(ctx, tid, true, a, p)
	}, func(x query.ChallanRow) string { return x.ID })
	require.Equal(t, want(`SELECT id::text FROM purchase.jobwork_challans WHERE tenant_id = $1 AND job_worker_id = $2 AND state = 'open'`+newest, tidS, a),
		challans, "one job worker's open challans")
}

// collectPages reads a list page by page (7 rows a page, many pages) and answers every row's id in order.
func collectPages[T any](t *testing.T, read func(query.Page) (pagination.Page[T], error), id func(T) string) []string { // arch-test:bare-any-generic — a row collector.
	t.Helper()
	ids := []string{}
	p := query.Page{PageSize: 7}
	for range 100 {
		got, err := read(p)
		require.NoError(t, err)
		for _, x := range got.Items {
			ids = append(ids, id(x))
		}
		if !got.HasMore {
			return ids
		}
		p.Cursor, err = pagination.Decode(got.NextCursor)
		require.NoError(t, err)
	}
	t.Fatal("collectPages: more than 100 pages")
	return nil
}
