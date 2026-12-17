//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:raw-sql-justified — the plan gates seed thousands of documents and applications in one statement each as
// the schema owner (foreign keys off: the plan, not the document graph, is under test), plan the SHIPPED statement
// text, and read the shipped body of purchase.supplier_on_account_paise from the catalogue to plan it.

package adapters_test

import (
	"context"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// creditDocumentTables are the documents a credit is held by or set against.
var creditDocumentTables = []string{"purchase.supplier_payments", "purchase.bills", "purchase.opening_payables", "purchase.debit_notes"}

// seedCreditDocuments seeds, through owner (session_replication_role = replica), the documents of 5 companies
// md5(seed || k), 6,000 of each table a company over 200 suppliers md5(seed || 'sup' || j): payments (one in ten
// with money on account, one in fifty cancelled), bills, opening payables (one in ten an on-account payment of the
// old books, below zero) and debit notes (half naming no bill, one in ten with credit not yet applied). Row g is
// company g % 5's, of supplier 1 + g % 200 (a supplier is one company's: 200 is a multiple of 5), and named
// md5(seed || '<pay|bill|op|dn>' || g).
func seedCreditDocuments(t *testing.T, owner *pgx.Conn, seed string) {
	t.Helper()
	for _, s := range []string{
		`INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, paid_on, on_account_paise, created_at,
		        created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
		   SELECT md5($1::text || 'pay' || g)::uuid, md5($1::text || (g % 5))::uuid, g + 1, md5($1::text || 'sup' || (1 + g % 200))::uuid, 100, 'neft',
		          current_date - (g % 300), CASE WHEN g % 10 = 0 OR g % 50 = 7 THEN 100 ELSE 0 END, now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN g % 50 = 7 THEN now() END, CASE WHEN g % 50 = 7 THEN 'keyed twice' ELSE '' END, CASE WHEN g % 50 = 7 THEN gen_random_uuid() END
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO purchase.bills (id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review, supplier_state,
		        company_state, lines, taxable_paise, cgst_paise, sgst_paise, igst_paise, total_paise, paid_paise, debited_paise, outstanding_paise, version,
		        created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'bill' || g)::uuid, md5($1::text || (g % 5))::uuid, g + 1, md5($1::text || 'sup' || (1 + g % 200))::uuid, 'INV' || g,
		          'INV' || g, '2026-27', current_date - (g % 300), current_date - (g % 300) + 30, 'ok', '29', '29', '[]'::jsonb, 100, 0, 0, 0, 100, 0, 0, 100, 0,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days, open_paise, paid_paise,
		        outstanding_paise, import_id, version, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'op' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'sup' || (1 + g % 200))::uuid,
		          CASE WHEN g % 10 = 1 THEN 'on_account' ELSE 'bill' END, CASE WHEN g % 10 = 1 THEN 'OA' ELSE 'OLD' END || g,
		          current_date - 400 + (g % 90), current_date - 400 + (g % 90) + CASE WHEN g % 10 = 1 THEN 0 ELSE 30 END,
		          CASE WHEN g % 10 = 1 THEN 0 ELSE 30 END, CASE WHEN g % 10 = 1 THEN -100 ELSE 100 END, 0, CASE WHEN g % 10 = 1 THEN -100 ELSE 100 END,
		          md5($1::text || 'import' || (g % 5))::uuid, 0, now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO purchase.debit_notes (id, tenant_id, number_seq, supplier_id, bill_id, reason, lines, taxable_paise, amount_paise, created_at,
		        created_by_membership_id, status, requested_at, unapplied_paise)
		   SELECT md5($1::text || 'dn' || g)::uuid, md5($1::text || (g % 5))::uuid, g + 1, md5($1::text || 'sup' || (1 + g % 200))::uuid,
		          CASE WHEN g % 2 = 1 THEN md5($1::text || 'bill' || g)::uuid END, 'short', '[]'::jsonb, 100, 100, now() - (g || ' minutes')::interval,
		          gen_random_uuid(), 'issued', now(), CASE WHEN g % 10 = 0 THEN 100 ELSE 0 END
		   FROM generate_series(0, 29999) g`,
	} {
		_, err := owner.Exec(t.Context(), s, seed)
		require.NoError(t, err)
	}
}

// creditGateRows are the rows a credit gate seeded in tables: its 5 companies' and its tail's, for its one give-back.
func creditGateRows(seed string, tail pgtest.Tail, tables ...string) []pgtest.Rows {
	var out []pgtest.Rows
	for _, table := range tables {
		out = append(out, pgtest.Rows{Table: table, Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}},
			tail.Rows(table))
	}
	return out
}

// creditTail is the long tail of 5,000 small companies a credit gate plans beside, one row of each table apiece,
// copied from the gate's first company.
func creditTail(seed string) pgtest.Tail {
	return pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
}

// requireIndexReads requires every index read of the plan to be through one of want, each of them read, with
// its Index Cond fixing every column of keys by equality; and nothing scanned sequentially or sorted.
func requireIndexReads(t *testing.T, plan, what string, want []string, keys ...string) {
	t.Helper()
	require.Equal(t, want, pgtest.IndexNames(plan), "%s reads other indexes:\n%s", what, plan)
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		require.NotContains(t, []string{"Seq Scan", "Sort", "Incremental Sort"}, n.NodeType, "%s: %s of %s:\n%s", what, n.NodeType, n.Relation, plan)
		if n.IndexName == "" {
			return
		}
		for _, col := range keys {
			require.Regexp(t, `\b`+regexp.QuoteMeta(col)+` = `, n.IndexCond, "%s walks %s without fixing %s:\n%s", what, n.IndexName, col, plan)
		}
	})
}

// The three credit-application lists (a supplier's, a source's, a target's) each walk their own index to the page
// under a custom and a generic plan, with realistic statistics: 5 companies, 6,000 applications each over 200
// suppliers, ten per source, a reversal on every tenth, and every document they name, beside a tail of 5,000 small
// companies. The list read is the one that can run to many pages, the case a sort would cost: a large supplier
// (a tenth of its company's entries) and a large source (a payment applied a tenth of the time); a target holds a
// few entries. Each walks its index in order with the keyset as its boundary, stopping at the page, never sorting.
// Each row of the page then probes its reversal through uq_purchase_credit_applications_reverses and the numbers of
// its source and target through their documents' primary keys (a probe per row, never the company's documents).
// No Seq Scan, no Sort. (A supplier or a source with less than a page of entries may be read whole and sorted by the
// planner's choice, a bitmap read and a sort of a few dozen rows; the gate pins the shapes a sort would cost.)
func TestCreditApplicationLists_UseTheirIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	const seed = "cal"
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := creditTail(seed)
	tables := append([]string{"purchase.credit_applications"}, creditDocumentTables...)
	sharedPG.GiveBack(t, creditGateRows(seed, tail, tables...)...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	seedCreditDocuments(t, owner, seed)
	for _, s := range []string{
		// application g of company g % 5: source md5(seed || kind || (g % 3000)), a payment, an opening credit or a debit
		// note in turn by fives (ten applications each), and of supplier 1 + g % 200, but by fives one in ten is of the
		// company's large supplier 1 + g % 5 and the next one in ten from its large payment md5(seed || 'pay' || (g % 5));
		// target a bill or an opening payable md5(seed || kind || (15000 + g % 15000)) by parity, two entries each
		`INSERT INTO purchase.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, applied_on,
		        created_at, created_by_membership_id)
		   SELECT md5($1::text || 'ca' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'sup' || CASE WHEN (g / 5) % 10 = 0 THEN 1 + g % 5 ELSE 1 + g % 200 END)::uuid,
		          CASE WHEN (g / 5) % 10 = 1 THEN 'payment' ELSE (ARRAY['payment', 'opening', 'debit_note'])[1 + (g / 5) % 3] END,
		          md5($1::text || CASE WHEN (g / 5) % 10 = 1 THEN 'pay' || (g % 5)
		                                ELSE (ARRAY['pay', 'op', 'dn'])[1 + (g / 5) % 3] || (g % 3000) END)::uuid,
		          (ARRAY['bill', 'opening'])[1 + g % 2], md5($1::text || (ARRAY['bill', 'op'])[1 + g % 2] || (15000 + g % 15000))::uuid,
		          100, current_date, now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, reverses_id,
		        reason, applied_on, created_at, operator_person_id)
		   SELECT md5($1::text || 'rev' || a.g)::uuid, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise,
		          a.id, 'undone', current_date, a.created_at + interval '1 second', gen_random_uuid()
		   FROM (SELECT ca.*, g FROM generate_series(10, 30000, 10) g JOIN purchase.credit_applications ca ON ca.id = md5($1::text || 'ca' || g)::uuid) a`,
	} {
		_, err = owner.Exec(ctx, s, seed)
		require.NoError(t, err)
	}
	for _, table := range tables {
		_, err = owner.Exec(ctx, `ANALYZE `+table)
		require.NoError(t, err)
	}
	pgtest.SeedTail(t, owner, tail, tables...) // and analysed

	tid := pgtest.Company(seed, 0)
	var party, source, target string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'sup1')::uuid::text, md5($1::text || 'pay0')::uuid::text, md5($1::text || 'bill15002')::uuid::text`,
		seed).Scan(&party, &source, &target))
	reversal := pgtest.UniqueKeysWith(t, purchasePool(t), "purchase.credit_applications", "reverses_id")
	docKeys := map[string]pgtest.UniqueKeys{}
	keyIndexes := map[string]bool{}
	for _, table := range creditDocumentTables {
		docKeys[table] = pgtest.UniqueKeysWith(t, purchasePool(t), table, "id")
		for name := range docKeys[table].Indexes {
			keyIndexes[name] = true
		}
	}
	firstPage := func(filter string, id string) map[string]any {
		return map[string]any{"tenant_id": tid, filter: id, "cursor_created_at": time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), "cursor_id": "ffffffff-ffff-ffff-ffff-ffffffffffff", "row_limit": 51}
	}
	for _, tc := range []struct {
		name, index, column string
		named               map[string]any
	}{
		{"ListCreditApplicationsByParty", "idx_purchase_credit_apps_party", "party_id", firstPage("party_id", party)},
		{"ListCreditApplicationsBySource", "idx_purchase_credit_apps_source", "source_id", firstPage("source_id", source)},
		{"ListCreditApplicationsByTarget", "idx_purchase_credit_apps_target", "target_id", firstPage("target_id", target)},
	} {
		st := pgtest.ShippedStatement(t, "sql/credit_applications.sql", tc.name)
		for mode, plan := range st.PlanBoth(t, purchasePool(t), tid, st.Args(t, nil, tc.named)...) {
			what := tc.name + " " + mode
			// the credit_applications reads: the list's own index to the page, the reversal key per row; the
			// documents' keys are the probes RequireProbes pins below
			var own []string
			for _, n := range pgtest.IndexNames(plan) {
				if !keyIndexes[n] {
					own = append(own, n)
				}
			}
			want := []string{tc.index, "uq_purchase_credit_applications_reverses"}
			slices.Sort(want)
			require.Equal(t, want, own, "%s reads credit_applications through other indexes:\n%s", what, plan)
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				require.NotContains(t, []string{"Seq Scan", "Sort", "Incremental Sort"}, n.NodeType, "%s: %s of %s:\n%s", what, n.NodeType, n.Relation, plan)
				if n.IndexName == tc.index {
					require.Equal(t, "Index Scan", n.NodeType, "%s walks %s by %s:\n%s", what, tc.index, n.NodeType, plan)
					require.Regexp(t, `\btenant_id = .*\b`+tc.column+` = `, n.IndexCond, "%s walks %s without fixing tenant_id and %s:\n%s", what, tc.index, tc.column, plan)
					require.Contains(t, n.IndexCond, "ROW(created_at, id) < ROW(", "%s reads past the page: the keyset is no boundary of %s:\n%s", what, tc.index, plan)
				}
			})
			reversal.RequireKeyReadsToProbe(t, plan, what)
			for _, table := range creditDocumentTables {
				docKeys[table].RequireProbes(t, plan, what)
			}
		}
	}
}

// What stands to a supplier's credit is read through the three partial indexes of the live credits, under a
// custom and a generic plan, beside a tail of 5,000 small companies: the supplier's credits list
// (ListSupplierCredits) and every sum of purchase.supplier_on_account_paise, whose body is planned as the catalogue
// holds it (a SQL function with sub-selects is never inlined, so a plan of its call shows none of its reads; its
// body is what runs, under a generic plan). Each index read fixes the company and the supplier; no Seq Scan, no Sort.
func TestSupplierCredits_ReadsThePartialIndexes(t *testing.T) {
	ctx := t.Context()
	const seed = "crd"
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := creditTail(seed)
	sharedPG.GiveBack(t, creditGateRows(seed, tail, creditDocumentTables...)...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	seedCreditDocuments(t, owner, seed)
	for _, table := range creditDocumentTables {
		_, err = owner.Exec(ctx, `ANALYZE `+table)
		require.NoError(t, err)
	}
	pgtest.SeedTail(t, owner, tail, creditDocumentTables...) // and analysed

	tid := pgtest.Company(seed, 0)
	var sup, body string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'sup1')::uuid::text`, seed).Scan(&sup))
	require.NoError(t, owner.QueryRow(ctx, `SELECT prosrc FROM pg_proc WHERE oid = 'purchase.supplier_on_account_paise(uuid, uuid)'::regprocedure`).Scan(&body))
	body = regexp.MustCompile(`\bp_tenant\b`).ReplaceAllString(body, "$$1::uuid")
	body = regexp.MustCompile(`\bp_supplier\b`).ReplaceAllString(body, "$$2::uuid")
	want := []string{"idx_purchase_dn_supplier_unapplied", "idx_purchase_opening_payables_supplier_credit", "idx_purchase_payments_supplier_on_account"}

	list := pgtest.ShippedStatement(t, "sql/payments.sql", "ListSupplierCredits")
	for name, plans := range map[string]map[string]string{
		"ListSupplierCredits":       list.PlanBoth(t, purchasePool(t), tid, list.Args(t, nil, map[string]any{"tenant_id": tid, "supplier_id": sup})...),
		"supplier_on_account_paise": pgtest.Statement{SQL: body}.PlanBoth(t, purchasePool(t), tid, tid, sup),
	} {
		for mode, plan := range plans {
			requireIndexReads(t, plan, name+" "+mode, want, "tenant_id", "supplier_id")
		}
	}
}

// The read of a credit write's targets' suppliers (ListTargetSuppliers, the supplier money lock's R2) probes each
// table's primary key, one key per id named, under a custom and a generic plan, with realistic statistics: 5
// companies of 6,000 of each document over 200 suppliers, beside a tail of 5,000 small companies. A write names up to
// a hundred targets; never a sequential scan of the company's bills or opening payables.
func TestTargetSuppliers_ProbeTheirKeysUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	const seed = "tsp"
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := creditTail(seed)
	sharedPG.GiveBack(t, creditGateRows(seed, tail, creditDocumentTables...)...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	seedCreditDocuments(t, owner, seed)
	for _, table := range creditDocumentTables {
		_, err = owner.Exec(ctx, `ANALYZE `+table)
		require.NoError(t, err)
	}
	pgtest.SeedTail(t, owner, tail, creditDocumentTables...) // and analysed

	tid := pgtest.Company(seed, 0)
	var billIDs, openingIDs []string
	require.NoError(t, owner.QueryRow(ctx, `SELECT array_agg(md5($1::text || 'bill' || g)::uuid::text), array_agg(md5($1::text || 'op' || g)::uuid::text)
		FROM generate_series(0, 495, 5) g`, seed).Scan(&billIDs, &openingIDs)) // company 0's: g % 5 = 0
	st := pgtest.ShippedStatement(t, "sql/supplier_money.sql", "ListTargetSuppliers")
	named := map[string]any{"tenant_id": tid, "bill_ids": billIDs, "opening_ids": openingIDs}
	for mode, plan := range st.PlanBoth(t, purchasePool(t), tid, st.Args(t, nil, named)...) {
		what := "ListTargetSuppliers " + mode
		require.Empty(t, seqScanned(t, plan), "%s scans sequentially:\n%s", what, plan)
		for _, table := range []string{"purchase.bills", "purchase.opening_payables"} {
			pgtest.UniqueKeysWith(t, purchasePool(t), table, "id").RequireProbes(t, plan, what)
		}
	}
}

// The read of a payment's targets' balances under the supplier's money lock (ListTargetBalances, record payment's
// check before its first write) probes each table's primary key, one key per id named, under a custom and a generic
// plan, with realistic statistics: 5 companies of 6,000 of each document over 200 suppliers, beside a tail of 5,000
// small companies. A payment names up to a hundred targets; never a sequential scan of the company's bills or opening
// payables.
func TestTargetBalances_ProbeTheirKeysUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	const seed = "tbl"
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := creditTail(seed)
	sharedPG.GiveBack(t, creditGateRows(seed, tail, creditDocumentTables...)...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	seedCreditDocuments(t, owner, seed)
	for _, table := range creditDocumentTables {
		_, err = owner.Exec(ctx, `ANALYZE `+table)
		require.NoError(t, err)
	}
	pgtest.SeedTail(t, owner, tail, creditDocumentTables...) // and analysed

	tid := pgtest.Company(seed, 0)
	var billIDs, openingIDs []string
	require.NoError(t, owner.QueryRow(ctx, `SELECT array_agg(md5($1::text || 'bill' || g)::uuid::text), array_agg(md5($1::text || 'op' || g)::uuid::text)
		FROM generate_series(0, 495, 5) g`, seed).Scan(&billIDs, &openingIDs)) // company 0's: g % 5 = 0
	st := pgtest.ShippedStatement(t, "sql/supplier_money.sql", "ListTargetBalances")
	named := map[string]any{"tenant_id": tid, "bill_ids": billIDs, "opening_ids": openingIDs}
	for mode, plan := range st.PlanBoth(t, purchasePool(t), tid, st.Args(t, nil, named)...) {
		what := "ListTargetBalances " + mode
		require.Empty(t, seqScanned(t, plan), "%s scans sequentially:\n%s", what, plan)
		for _, table := range []string{"purchase.bills", "purchase.opening_payables"} {
			pgtest.UniqueKeysWith(t, purchasePool(t), table, "id").RequireProbes(t, plan, what)
		}
	}
}

// A source's live applications (ListLiveCreditApplicationsBySource) walk the source's entries through
// idx_purchase_credit_apps_source and probe each one's reversal through uq_purchase_credit_applications_reverses,
// under a custom and a generic plan, with realistic statistics: 5 companies of 6,000 applications, a large source
// of a few hundred entries beside ten-entry ones, a reversal on every third, beside a tail of 5,000 small
// companies. Never a join of the company's reversals as one set (under a generic plan, a merge anti-join read every
// reversal the company has: its whole history), never a sequential scan.
func TestLiveCreditApplicationsBySource_ProbeTheirReversalsUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	const seed = "lca"
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := creditTail(seed)
	const table = "purchase.credit_applications"
	sharedPG.GiveBack(t, creditGateRows(seed, tail, table)...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	for _, s := range []string{
		// application g of company g % 5, of source md5(seed || 'src' || (g % 3000)) (ten each), but by fives one in
		// ten of the company's large source md5(seed || 'big' || (g % 5)) (600 entries)
		`INSERT INTO purchase.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, applied_on,
		        created_at, created_by_membership_id)
		   SELECT md5($1::text || 'ca' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'sup' || (1 + g % 200))::uuid, 'payment',
		          md5($1::text || CASE WHEN (g / 5) % 10 = 0 THEN 'big' || (g % 5) ELSE 'src' || (g % 3000) END)::uuid,
		          'bill', md5($1::text || 'tgt' || g)::uuid, 100, current_date, now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO purchase.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, reverses_id,
		        reason, applied_on, created_at, operator_person_id)
		   SELECT md5($1::text || 'rev' || a.g)::uuid, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise,
		          a.id, 'undone', current_date, a.created_at + interval '1 second', gen_random_uuid()
		   FROM (SELECT ca.*, g FROM generate_series(3, 30000, 3) g JOIN purchase.credit_applications ca ON ca.id = md5($1::text || 'ca' || g)::uuid) a`,
	} {
		_, err = owner.Exec(ctx, s, seed)
		require.NoError(t, err)
	}
	_, err = owner.Exec(ctx, `ANALYZE purchase.credit_applications`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, table) // and analysed

	tid := pgtest.Company(seed, 0)
	var big, small string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'big0')::uuid::text, md5($1::text || 'src10')::uuid::text`, seed).Scan(&big, &small))
	reversal := pgtest.UniqueKeysWith(t, purchasePool(t), table, "reverses_id")
	st := pgtest.ShippedStatement(t, "sql/credit_applications.sql", "ListLiveCreditApplicationsBySource")
	for name, source := range map[string]string{"large source": big, "small source": small} {
		named := map[string]any{"tenant_id": tid, "source_id": source}
		for mode, plan := range st.PlanBoth(t, purchasePool(t), tid, st.Args(t, nil, named)...) {
			what := "ListLiveCreditApplicationsBySource " + name + " " + mode
			want := []string{"idx_purchase_credit_apps_source", "uq_purchase_credit_applications_reverses"}
			slices.Sort(want)
			require.Equal(t, want, pgtest.IndexNames(plan), "%s reads credit_applications through other indexes:\n%s", what, plan)
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				require.NotContains(t, []string{"Seq Scan", "Merge Join", "Hash Join", "Hash", "Merge Append"}, n.NodeType, "%s: %s of %s joins or scans the company's reversals as one set:\n%s", what, n.NodeType, n.Relation, plan)
				if n.IndexName == "idx_purchase_credit_apps_source" {
					require.Regexp(t, `\btenant_id = .*\bsource_id = `, n.IndexCond, "%s walks the index without fixing tenant_id and source_id:\n%s", what, plan)
				}
			})
			reversal.RequireKeyReadsToProbe(t, plan, what)
		}
	}
}
