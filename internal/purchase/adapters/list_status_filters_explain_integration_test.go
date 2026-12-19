//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:raw-sql-justified — seeds thousands of rows per table in one statement as the schema owner (FK
// triggers off: the plan, not the document graph, is under test) and plans the SHIPPED statement text.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
)

// The status filters of goods in and cancelled bills read an index keyed by the status, beside the long tail of
// small companies; live bills (nearly all) read the created-order index, the status an index condition; the return-due filter of job work walks the open challans in created order and drops the others
// (bounded by the company's open challans, not by its history).
func TestListPages_StatusFiltersPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tables := []string{"suppliers", "goods_receipts", "bills", "jobwork_challans"}
	tail := pgtest.Tail{Seed: "pk", From: 5, To: 5004, Each: 1, Like: pgtest.Company("pk", 0)}
	var seeded []pgtest.Rows
	for _, table := range tables {
		seeded = append(seeded, pgtest.Rows{Table: "purchase." + table, Where: `tenant_id IN (SELECT md5('pk' || g)::uuid FROM generate_series(0, 4) g)`}, tail.Rows("purchase."+table))
	}
	sharedPG.GiveBack(t, seeded...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)

	// document g belongs to company g % 5; supbig takes half of pk0's, the 30 cancelled ones among them
	const supplier = `CASE WHEN g % 5 = 0 AND (g / 25) % 2 = 0 THEN md5('supbig') ELSE md5('sup' || (1 + g % 200)) END::uuid`
	for _, s := range []string{
		`INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
		   SELECT md5('sup' || g)::uuid, md5('pk' || (g % 5))::uuid, 'Supplier ' || g, 'other', '29', true, 0, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 200) g
		 UNION ALL SELECT md5('supbig')::uuid, md5('pk0')::uuid, 'supbig', 'other', '29', true, 0, now(), now(), gen_random_uuid()`,
		`INSERT INTO purchase.goods_receipts (id, tenant_id, number_seq, supplier_id, supplier_ref, received_on, billing, lines, version, created_at, created_by_membership_id, status, requested_at, cancelled_at)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, ` + supplier + `, 'CH-' || g, current_date, 'unbilled', '[]'::jsonb, 0,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN g % 1000 = 10 THEN 'cancelled' WHEN (g / 5) % 3 = 1 THEN 'pending' ELSE 'received' END, now(),
		          CASE WHEN g % 1000 = 10 THEN now() END
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.bills (id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review, supplier_state, company_state,
		        lines, taxable_paise, cgst_paise, sgst_paise, igst_paise, total_paise, paid_paise, debited_paise, outstanding_paise, version, created_at, updated_at, created_by_membership_id, status, cancelled_at)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, ` + supplier + `, 'INV' || g, 'INV' || g, '2026-27', current_date, current_date, 'ok', '29', '29',
		          '[]'::jsonb, 100, 0, 0, 0, 100, 0, 0, CASE WHEN g % 1000 = 10 THEN 0 ELSE 100 END, 0,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid(),
		          CASE WHEN g % 1000 = 10 THEN 'cancelled' ELSE 'live' END, CASE WHEN g % 1000 = 10 THEN now() END
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.jobwork_challans (id, tenant_id, number_seq, job_worker_id, challan_date, state, lines, total_value_paise, version, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), md5('pk' || (g % 5))::uuid, g, ` + supplier + `, current_date - (g % 730), (ARRAY['open','closed'])[1 + (g / 5) % 2], '[]'::jsonb, 100, 0,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
	} {
		_, err = owner.Exec(ctx, s)
		require.NoError(t, err)
	}
	for _, table := range tables {
		pgtest.SeedTail(t, owner, tail, "purchase."+table) // and analysed
	}
	var tid, big string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pk0')::uuid::text, md5('supbig')::uuid::text`).Scan(&tid, &big))
	page := func(extra map[string]any) map[string]any { return pageArgs(tid, extra) }
	of := func(extra map[string]any) map[string]any {
		return page(mergeArgs(map[string]any{"supplier_ids": []string{big}}, extra))
	}
	const (
		byTenant = "tenant_id = "
		keyset   = "created_at"
		bySup    = "supplier_id = "
		grnKey   = "goods_receipts_pkey"
		billKey  = "bills_pkey"
	)
	receipts := func(status string) listCase {
		return listCase{status + " receipts", "sql/goods_receipts.sql", "ListGoodsReceiptsPage", page(map[string]any{"status": status}),
			reads{"idx_purchase_grn_tenant_status_created": {byTenant, "status = ", keyset}}, walk}
	}
	rareReceipts := receipts("cancelled")
	rareReceipts.shape = bounded
	cases := []listCase{
		receipts("received"), receipts("pending"), rareReceipts,
		{"live bills", "sql/bills.sql", "ListBillsPage", page(map[string]any{"status": "live"}),
			reads{"idx_purchase_bills_tenant_created": {byTenant, "status = ", keyset}}, walk},
		{"cancelled bills", "sql/bills.sql", "ListBillsPage", page(map[string]any{"status": "cancelled"}),
			reads{"idx_purchase_bills_tenant_status_created": {byTenant}}, bounded},
		{"a supplier's received receipts", "sql/goods_receipts.sql", "ListGoodsReceiptsPageOfSuppliers", of(map[string]any{"status": "received"}),
			seeks("idx_purchase_grn_tenant_supplier_status_created", grnKey, bySup, "status = ", keyset), seek},
		{"a supplier's cancelled receipts", "sql/goods_receipts.sql", "ListGoodsReceiptsPageOfSuppliers", of(map[string]any{"status": "cancelled"}),
			seeks("idx_purchase_grn_tenant_supplier_status_created", grnKey, bySup, "status = ", keyset), seek},
		{"a supplier's live bills", "sql/bills.sql", "ListBillsPageOfSuppliers", of(map[string]any{"status": "live"}),
			seeks("idx_purchase_bills_tenant_supplier_created", billKey, bySup, "status = ", keyset), seek},
		{"a supplier's cancelled bills", "sql/bills.sql", "ListBillsPageOfSuppliers", of(map[string]any{"status": "cancelled"}),
			seeks("idx_purchase_bills_tenant_supplier_status_created", billKey, bySup, keyset), seek},
	}
	for _, tc := range cases {
		requirePage(t, tc, planOf(t, tc, tid, false))
	}

	// return due, the company: a narrow due range is the date index's condition (only the due challans are read);
	// a wide one (half the open challans are overdue here) walks the open challans in created order with no sort.
	// A job worker's walk drops the others on its open index.
	lastDue := company.BusinessDay(time.Now()).AddDate(0, 0, -365)
	for _, due := range []struct {
		name, index string
		bounds      map[string]any
	}{
		{"due soon", "idx_purchase_jw_tenant_open_date", map[string]any{"sent_after": lastDue, "sent_by": lastDue.AddDate(0, 0, 30)}},
		{"overdue", "idx_purchase_jw_open_created", map[string]any{"sent_by": lastDue}},
	} {
		args := mergeArgs(map[string]any{"open_only": true}, due.bounds)
		companyPage := listCase{name: due.name, file: "sql/jobwork.sql", stmt: "ListJobworkChallansPage", named: page(args), reads: reads{}}
		plan := planOf(t, companyPage, tid, false)
		// the supplier names may be joined by a scan of the small suppliers table
		require.Subset(t, []string{due.index, "suppliers_pkey"}, pgtest.IndexNames(plan), "%s:\n%s", due.name, plan)
		require.Contains(t, pgtest.IndexNames(plan), due.index, "%s:\n%s", due.name, plan)
		if due.name == "due soon" {
			require.Regexp(t, `"Index Cond": "[^"]*challan_date`, plan, "%s reads the due range only", due.name)
		} else {
			require.NotContains(t, plan, `"Sort"`, "%s walks in created order:\n%s", due.name, plan)
		}

		worker := listCase{name: due.name + " of a job worker", file: "sql/jobwork.sql", stmt: "ListJobworkChallansPageOfSuppliers", named: of(args),
			reads: reads{"idx_purchase_jw_worker_open_created": nil, "jobwork_challans_pkey": nil}}
		plan = planOf(t, worker, tid, false)
		require.Equal(t, []string{"idx_purchase_jw_worker_open_created", "jobwork_challans_pkey", "suppliers_pkey"}, pgtest.IndexNames(plan), "%s:\n%s", worker.name, plan)
		require.NotContains(t, plan, `"Seq Scan"`, worker.name)
	}
}
