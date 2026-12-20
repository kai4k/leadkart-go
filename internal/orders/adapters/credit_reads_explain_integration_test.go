//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.
// arch-test:raw-sql-justified — the plan gates seed 30,000 receipts, invoices, openings, their receivables and
// applications in one statement each as the schema owner (foreign keys off: the plan, not the document graph, is under
// test), plan the SHIPPED statement text, and give every row back.

package adapters_test

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// creditReadTables are the tables the credit reads plan over: the applications, and every document they name or that
// holds a credit.
var creditReadTables = []string{"orders.credit_applications", "orders.receipts", "orders.invoices", "orders.opening_receivables", "orders.receivables"}

// seedCreditReads seeds, through owner (session_replication_role = replica, foreign keys off), the books of 5 companies
// md5(seed || k): 30,000 of each document over 400 customers md5(seed || 'c' || j). Document g is company g % 5's and
// customer g % 400's (a customer is one company's: 400 is a multiple of 5), the customer's document i = g / 400 (75 of
// each kind a customer), in the states production leaves them:
//   - receipt md5(seed || 'r' || g), RCT g + 1, received over the last 300 days: most set against bills (nothing on
//     account); by i, one in ten money on account (1,000.00, the credits the applications draw on), one in fifty
//     cancelled (whole), one in fifty pending and one in fifty held for an order (whole, on its order), one in fifty a
//     token applied at its invoice (nothing on account);
//   - invoice md5(seed || 'inv' || g) of order md5(seed || 'ord' || g), and its receivable: most owing, one in fifty
//     (by i) paid and credited in full after (a full return: overpaid, below zero);
//   - opening md5(seed || 'op' || g) and its receivable: a bill owing, one in ten (by i) an opening credit (on account,
//     below zero).
//
// Then 30,000 applications of 0.01 each, application g of company g % 5 and of customer c: c is the customer g % 400,
// but for one in five (by fives) the company's large customer, customer g % 5 (a fifth of the company's entries). By
// fives, each sets one of c's credits against one of c's bills that owe: a receipt on account (i % 10 = 0), an opening
// credit (i % 10 = 1) or an overpaid invoice (i % 50 = 9), against an invoice or an opening bill (by parity) with i % 10
// in 2..8, about two entries a target; half of the large customer's from its large receipt, receipt g % 5. A reversal
// undoes every tenth. Last, the documents carry what the entries moved, as the write keeps them: each receipt's money on
// account, each source's applied_out_paise and each target's applied_in_paise, the receivable's outstanding with them.
func seedCreditReads(t *testing.T, owner *pgx.Conn, seed string) {
	t.Helper()
	// the seeded companies' entries, net: an application +amount, a reversal -amount
	const net = `SELECT tenant_id, %[1]s_kind AS kind, %[1]s_id AS id, sum(CASE WHEN reverses_id IS NULL THEN amount_paise ELSE -amount_paise END) AS net
		FROM orders.credit_applications WHERE tenant_id IN (SELECT md5($1::text || k)::uuid FROM generate_series(0, 4) k) GROUP BY 1, 2, 3`
	for _, s := range []string{
		`INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, order_id,
		        earmark, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
		   SELECT md5($1::text || 'r' || g)::uuid, md5($1::text || (g % 5))::uuid, g + 1, md5($1::text || 'c' || (g % 400))::uuid,
		          CASE WHEN (g / 400) % 10 = 0 THEN 100000 ELSE 100 END, 'neft', current_date - (g % 300),
		          CASE WHEN (g / 400) % 10 = 0 THEN 100000 WHEN (g / 400) % 50 IN (7, 13, 23) THEN 100 ELSE 0 END,
		          CASE WHEN (g / 400) % 50 IN (13, 23, 33) THEN md5($1::text || 'ord' || g)::uuid END,
		          CASE (g / 400) % 50 WHEN 13 THEN 'pending' WHEN 23 THEN 'held' WHEN 33 THEN 'applied' ELSE 'none' END,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN (g / 400) % 50 = 7 THEN now() END, CASE WHEN (g / 400) % 50 = 7 THEN 'keyed twice' ELSE '' END,
		          CASE WHEN (g / 400) % 50 = 7 THEN gen_random_uuid() END
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq, number_display, subtotal_paise, tax_paise,
		        grand_total_paise, issued_at, issued_by_membership_id, terms_days, due_on, company_state_code, place_of_supply, round_off_rule, customer_lead_id, buyer_name)
		   SELECT md5($1::text || 'inv' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'ord' || g)::uuid, 'invoice', '2026-27', g + 1,
		          'INV/2026-27/' || g, 1000, 0, 1000, now() - (g || ' minutes')::interval, gen_random_uuid(), 30, current_date + 30, '29', '29', false, md5($1::text || 'c' || (g % 400))::uuid, 'Buyer'
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
		        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'inv' || g)::uuid, md5($1::text || 'ord' || g)::uuid,
		          md5($1::text || 'c' || (g % 400))::uuid, 'INV/2026-27/' || g, now() - (g || ' minutes')::interval, 1000,
		          CASE WHEN (g / 400) % 50 = 9 THEN 1000 ELSE 0 END, CASE WHEN (g / 400) % 50 = 9 THEN 1000 ELSE 0 END,
		          CASE WHEN (g / 400) % 50 = 9 THEN -1000 ELSE 1000 END, now(), gen_random_uuid(), current_date + 30
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days, open_paise, import_id,
		        created_at, created_by_membership_id)
		   SELECT md5($1::text || 'op' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'c' || (g % 400))::uuid,
		          CASE WHEN (g / 400) % 10 = 1 THEN 'on_account' ELSE 'bill' END, CASE WHEN (g / 400) % 10 = 1 THEN 'OA-' ELSE 'OLD-' END || g,
		          current_date - 400 + (g % 90), current_date - 400 + (g % 90) + CASE WHEN (g / 400) % 10 = 1 THEN 0 ELSE 30 END,
		          CASE WHEN (g / 400) % 10 = 1 THEN 0 ELSE 30 END, CASE WHEN (g / 400) % 10 = 1 THEN -100000 ELSE 1000 END, gen_random_uuid(), now(),
		          gen_random_uuid()
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
		        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'op' || g)::uuid, md5($1::text || 'c' || (g % 400))::uuid,
		          CASE WHEN (g / 400) % 10 = 1 THEN 'OA-' ELSE 'OLD-' END || g, now(),
		          CASE WHEN (g / 400) % 10 = 1 THEN -100000 ELSE 1000 END, 0, 0, CASE WHEN (g / 400) % 10 = 1 THEN -100000 ELSE 1000 END, now(),
		          gen_random_uuid(), current_date - 370 + (g % 90)
		   FROM generate_series(0, 29999) g`,
		// the source's i: a receipt on account 10 * (g / 400 % 8), an opening credit 1 + 10 * (g / 400 % 8), an overpaid
		// invoice 9 + 50 * (g / 400 % 2); the target's 2 + 10 * (g / 400 % 7) + g / 2800 % 7 (i % 10 in 2..8: a bill)
		`INSERT INTO orders.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, applied_on,
		        created_at, created_by_membership_id)
		   SELECT md5($1::text || 'ca' || s.g)::uuid, md5($1::text || (s.g % 5))::uuid, md5($1::text || 'c' || s.c)::uuid, s.kind,
		          md5($1::text || CASE WHEN (s.g / 5) % 10 = 1 THEN 'r' || (s.g % 5)
		                               WHEN s.kind = 'receipt' THEN 'r' || (s.c + 400 * 10 * ((s.g / 400) % 8))
		                               WHEN s.kind = 'opening' THEN 'op' || (s.c + 400 * (1 + 10 * ((s.g / 400) % 8)))
		                               ELSE 'inv' || (s.c + 400 * (9 + 50 * ((s.g / 400) % 2))) END)::uuid,
		          (ARRAY['invoice', 'opening'])[1 + s.g % 2],
		          md5($1::text || (ARRAY['inv', 'op'])[1 + s.g % 2] || (s.c + 400 * (2 + 10 * ((s.g / 400) % 7) + (s.g / 2800) % 7)))::uuid,
		          1, current_date, now() - (s.g || ' minutes')::interval, gen_random_uuid()
		   FROM (SELECT g, CASE WHEN (g / 5) % 10 IN (0, 1) THEN g % 5 ELSE g % 400 END AS c,
		                CASE WHEN (g / 5) % 10 = 1 THEN 'receipt' ELSE (ARRAY['receipt', 'opening', 'invoice'])[1 + (g / 5) % 3] END AS kind
		         FROM generate_series(1, 30000) g) s`,
		`INSERT INTO orders.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, reverses_id,
		        reason, applied_on, created_at, operator_person_id)
		   SELECT md5($1::text || 'rev' || a.g)::uuid, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise,
		          a.id, 'undone', current_date, a.created_at + interval '1 second', gen_random_uuid()
		   FROM (SELECT ca.*, g FROM generate_series(10, 30000, 10) g JOIN orders.credit_applications ca ON ca.id = md5($1::text || 'ca' || g)::uuid) a`,
		// what the entries moved: a receipt's money on account, a credit's applied out, a bill's applied in
		`UPDATE orders.receipts r SET on_account_paise = r.on_account_paise - s.net
		   FROM (` + fmt.Sprintf(net, "source") + `) s WHERE s.kind = 'receipt' AND r.tenant_id = s.tenant_id AND r.id = s.id`,
		`UPDATE orders.receivables v SET applied_out_paise = s.net, outstanding_paise = v.outstanding_paise + s.net
		   FROM (` + fmt.Sprintf(net, "source") + `) s
		   WHERE s.kind IN ('opening', 'invoice') AND v.tenant_id = s.tenant_id AND v.document_kind = s.kind AND v.document_id = s.id`,
		`UPDATE orders.receivables v SET applied_in_paise = s.net, outstanding_paise = v.outstanding_paise - s.net
		   FROM (` + fmt.Sprintf(net, "target") + `) s
		   WHERE v.tenant_id = s.tenant_id AND v.document_kind = s.kind AND v.document_id = s.id`,
	} {
		_, err := owner.Exec(t.Context(), s, seed)
		require.NoError(t, err)
	}
	// every source still holds credit and every target still owes: the entries never went past either
	var overdrawn int
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM orders.receipts WHERE tenant_id IN (SELECT md5($1::text || k)::uuid FROM generate_series(0, 4) k)
		   AND amount_paise = 100000 AND on_account_paise <= 0)
		+ (SELECT count(*) FROM orders.receivables WHERE tenant_id IN (SELECT md5($1::text || k)::uuid FROM generate_series(0, 4) k)
		   AND ((applied_out_paise > 0 AND outstanding_paise >= 0) OR (applied_in_paise > 0 AND outstanding_paise <= 0)))`, seed).Scan(&overdrawn))
	require.Zero(t, overdrawn, "a seeded entry overdrew its source or overpaid its target")
	for _, table := range creditReadTables {
		_, err := owner.Exec(t.Context(), `ANALYZE `+table)
		require.NoError(t, err)
	}
}

// creditReadsGate seeds the gate's books beside a tail of 5,000 small companies (one row of each table apiece, copied
// from the first company), gives every row back after the gate, and answers the owner connection and the company.
func creditReadsGate(t *testing.T, seed string) (*pgx.Conn, string) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	var give []pgtest.Rows
	for _, table := range creditReadTables {
		give = append(give, pgtest.Rows{Table: table, Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}},
			tail.Rows(table))
	}
	sharedPG.GiveBack(t, give...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	seedCreditReads(t, owner, seed)
	pgtest.SeedTail(t, owner, tail, creditReadTables...) // and analysed
	return owner, pgtest.Company(seed, 0)
}

// gateKey is md5(seed || tag || g) as uuid text: a seeded document's id.
func gateKey(t *testing.T, owner *pgx.Conn, seed, tag string, g int) string {
	t.Helper()
	var id string
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT md5($1::text || $2::text || $3::int)::uuid::text`, seed, tag, g).Scan(&id))
	return id
}

// Task 14: the three credit-application lists (a customer's, a source's, a target's) each walk their own index to the
// page under a custom and a generic plan: the large customer (a fifth of its company's entries) and the large receipt
// (a tenth) are the lists that run to many pages, the case a sort would cost; a target holds a few entries. Each walks
// its index in order with the company, the filter and the keyset in its Index Cond, stopping at the page, and probes
// each row's reversal through uq_orders_credit_applications_reverses: exactly those two indexes, no Seq Scan, no Sort.
// The page's documents' numbers (ListCreditDocumentNumbers, read after the page is cut) are a probe of each document's
// key, a receipt's, an invoice's, or an opening's receivable (where its number lives), one per document named, never a
// table's rows.
func TestCreditApplicationLists_UseTheirIndexUnderCustomAndGenericPlans(t *testing.T) {
	const seed = "cal"
	owner, tid := creditReadsGate(t, seed)
	party, source, target := gateKey(t, owner, seed, "c", 0), gateKey(t, owner, seed, "r", 0), gateKey(t, owner, seed, "inv", 810)
	for column, id := range map[string]string{"party_id": party, "source_id": source} {
		var entries int
		require.NoError(t, owner.QueryRow(t.Context(), `SELECT count(*) FROM orders.credit_applications WHERE tenant_id = $1 AND `+column+` = $2`,
			tid, id).Scan(&entries))
		require.Greater(t, entries, 4*51, "the large %s's list runs to many pages", column)
	}

	reversal := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.credit_applications", "reverses_id")
	for _, tc := range []struct{ name, index, column, id string }{
		{"ListCreditApplicationsByParty", "idx_orders_credit_apps_party", "party_id", party},
		{"ListCreditApplicationsBySource", "idx_orders_credit_apps_source", "source_id", source},
		{"ListCreditApplicationsByTarget", "idx_orders_credit_apps_target", "target_id", target},
	} {
		st := pgtest.ShippedStatement(t, "sql/credit_applications.sql", tc.name)
		named := map[string]any{"tenant_id": tid, tc.column: tc.id, "cursor_created_at": time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC),
			"cursor_id": "ffffffff-ffff-ffff-ffff-ffffffffffff", "row_limit": 51}
		for mode, plan := range st.PlanBoth(t, ordersPool(t), tid, st.Args(t, nil, named)...) {
			what := tc.name + " " + mode
			want := []string{tc.index, "uq_orders_credit_applications_reverses"}
			slices.Sort(want)
			require.Equal(t, want, pgtest.IndexNames(plan), "%s reads other indexes:\n%s", what, plan)
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				require.NotContains(t, []string{"Seq Scan", "Sort", "Incremental Sort"}, n.NodeType, "%s: %s of %s:\n%s", what, n.NodeType, n.Relation, plan)
				if n.IndexName == tc.index {
					require.Equal(t, "Index Scan", n.NodeType, "%s walks %s by %s:\n%s", what, tc.index, n.NodeType, plan)
					require.Regexp(t, `\btenant_id = .*\b`+tc.column+` = `, n.IndexCond, "%s walks %s without fixing tenant_id and %s:\n%s", what,
						tc.index, tc.column, plan)
					require.Contains(t, n.IndexCond, "ROW(created_at, id) < ROW(", "%s reads past the page: the keyset is no bound of %s:\n%s", what,
						tc.index, plan)
				}
			})
			reversal.RequireKeyReadsToProbe(t, plan, what)
		}
	}

	// a page's documents: 100, the three kinds of company 0's
	var kinds, ids []string
	for g := 0; g < 500; g += 5 {
		kind := []string{"receipt", "invoice", "opening"}[g/5%3]
		tag := map[string]string{"receipt": "r", "invoice": "inv", "opening": "op"}[kind]
		kinds, ids = append(kinds, kind), append(ids, gateKey(t, owner, seed, tag, g))
	}
	keys := map[string]pgtest.UniqueKeys{}
	keyIndexes := map[string]bool{"receivables_pkey": true}
	for _, table := range []string{"orders.receipts", "orders.invoices"} {
		keys[table] = pgtest.UniqueKeysWith(t, ordersPool(t), table, "id")
		for name := range keys[table].Indexes {
			keyIndexes[name] = true
		}
	}
	// the projection's key (tenant_id, document_kind, document_id), its kind a cast varchar the key probe matcher does
	// not read, so its probe is pinned here (as TestCreditReads_ pins ListCreditBalances')
	pkCond := regexp.MustCompile(`\btenant_id = .*\(document_kind\)::text = [^A].*\bdocument_id = [^A]`)
	st := pgtest.ShippedStatement(t, "sql/credit_applications.sql", "ListCreditDocumentNumbers")
	for mode, plan := range st.PlanBoth(t, ordersPool(t), tid, st.Args(t, nil, map[string]any{"tenant_id": tid, "kinds": kinds, "ids": ids})...) {
		what := "ListCreditDocumentNumbers " + mode
		for _, name := range pgtest.IndexNames(plan) {
			require.True(t, keyIndexes[name], "%s reads %s, no document's key:\n%s", what, name, plan)
		}
		for table, k := range keys {
			k.RequireProbes(t, plan, what+" "+table)
		}
		receivables := 0
		pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
			require.NotContains(t, []string{"Seq Scan", "Bitmap Heap Scan", "Sort"}, n.NodeType, "%s: %s of %s:\n%s", what, n.NodeType, n.Relation, plan)
			if n.Relation == "receivables" {
				receivables++
				require.Equal(t, "Index Scan", n.NodeType, "%s:\n%s", what, plan)
				require.Equal(t, "receivables_pkey", n.IndexName, "%s:\n%s", what, plan)
				require.Regexp(t, pkCond, n.IndexCond, "%s probes an opening's receivable without fixing its key:\n%s", what, plan)
			}
		})
		require.Positive(t, receivables, "%s never reads an opening's number from its receivable:\n%s", what, plan)
	}
}

// Task 14: a customer's credits (ListCustomerCredits) read the two partial indexes of the live credits, the receipts
// with money on account (idx_orders_receipts_customer_on_account: not cancelled, not pending or held) and the
// receivables below zero (idx_orders_receivables_tenant_credits), each fixing the company and the customer, and an
// opening credit's bill date by a probe of the opening's key: the customer's live credits only, never its history of
// receipts and bills. Under a custom and a generic plan; no Seq Scan, no Sort.
func TestCustomerCredits_ReadsThePartialIndexes(t *testing.T) {
	const seed = "ccr"
	owner, tid := creditReadsGate(t, seed)
	customer := gateKey(t, owner, seed, "c", 5)
	var receipts, receivables int
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM orders.receipts WHERE tenant_id = $1 AND customer_lead_id = $2
		 AND on_account_paise > 0 AND cancelled_at IS NULL AND earmark NOT IN ('pending', 'held')),
		(SELECT count(*) FROM orders.receivables WHERE tenant_id = $1 AND customer_lead_id = $2 AND outstanding_paise < 0)`, tid, customer).
		Scan(&receipts, &receivables))
	require.Positive(t, receipts, "the customer holds money on account")
	require.Positive(t, receivables, "the customer holds credits below zero")

	openings := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.opening_receivables", "id")
	partial := []string{"idx_orders_receipts_customer_on_account", "idx_orders_receivables_tenant_credits"}
	st := pgtest.ShippedStatement(t, "sql/credit_applications.sql", "ListCustomerCredits")
	for mode, plan := range st.PlanBoth(t, ordersPool(t), tid, st.Args(t, nil, map[string]any{"tenant_id": tid, "customer_lead_id": customer})...) {
		what := "ListCustomerCredits " + mode
		var own []string
		for _, name := range pgtest.IndexNames(plan) {
			if _, key := openings.Indexes[name]; !key {
				own = append(own, name)
			}
		}
		require.Equal(t, partial, own, "%s reads other indexes:\n%s", what, plan)
		pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
			require.NotContains(t, []string{"Seq Scan", "Sort", "Incremental Sort"}, n.NodeType, "%s: %s of %s:\n%s", what, n.NodeType, n.Relation, plan)
			if slices.Contains(partial, n.IndexName) {
				require.Regexp(t, `\btenant_id = .*\bcustomer_lead_id = `, n.IndexCond, "%s walks %s without fixing the company and the customer:\n%s", what,
					n.IndexName, plan)
			}
		})
		openings.RequireProbes(t, plan, what+": an opening's bill date")
	}
}
