//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the companies are seeded by bulk statements as the schema owner,
// on t.Context().
// arch-test:raw-sql-justified — seeds 30,000 receipts, their 30,000 orders, the effects of the cancelled ones and a tail
// of 5,000 small companies in bulk statements as the schema owner (foreign keys off: the plan, not the order graph, is
// under test) for realistic statistics.

package adapters_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Task 13, fix wave I3 (ADR 0089 sections 6 and 7): the receipts list reads each filter shape through its own index, and a Sort
// sees only what a LIMIT bounded. Five companies beside a tail of 5,000 small ones, the first holding half of 30,000 receipts
// (15,000), a big customer (3,000 more), a medium one (600 more) and a tail of small customers of 37; a third of the others
// hold a token earmarked to an order of the company, in every state production reaches it in, and about three in a hundred are
// cancelled, in company 0 too. The reader plans custom ([pg.Transactor.JoinTxPgxTenantCustomPlans]; the mode is pinned by
// TestListReaders_PlanCustom), so the neutral arms fold:
//   - the company's list (the first page and a later one) and an order's walk the sort's own index with the keyset in the Index
//     Cond and no Sort; every status asked a rare one (cancelled, pending, held) reads the rare index, in the same order;
//   - a customer's, a rep's scope's (one walk per customer under its own LIMIT) read the customer index of the sort and sort only
//     what those LIMITs cut, however big the customer;
//   - a typed text reads the number and reference key indexes (at most key_limit of each, probed back by key) and its customers'
//     walks, and sorts only what those LIMITs cut.
//
// The facts a row carries are a probe each of a primary key (the order's, the effect's), never a scan. Never a Seq Scan, and the
// gate proves each Sort's input is under a Limit.
func TestReceiptReads_UseTheirIndexUnderCustomAndGenericPlans(t *testing.T) {
	const seed = "rcl"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	companies := pgtest.Rows{Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}}
	receiptRows, orderRows, effectRows := companies, companies, companies
	receiptRows.Table, orderRows.Table, effectRows.Table = "orders.receipts", "orders.orders", "orders.receipt_order_effects"
	sharedPG.GiveBack(t, effectRows, receiptRows, orderRows, tail.Rows("orders.receipts"))
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		// order g of company 0 when g is even, else of one of the other four. One in twelve is the order the receipt g is earmarked
		// to, in the state that receipt's earmark is reached in (the earmark below, by (g / 12) % 5): pending, the order has not
		// answered (quotation_approved, no token); held, the order took it as its token (token_paid); applied, its invoice's money
		// step applied it (invoiced); released order_cancelled, the order was cancelled with it (cancelled, keeping its ref);
		// released receipt_cancelled, the receipt was cancelled with an order choice: the order went back (quotation_approved) or
		// had moved on (invoiced, the step failed), its ref dropped either way. The others never had a receipt for them:
		// quotation_approved, or invoiced with a cleared cheque's line as their token.
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise,
		        grand_total_paise, number_seq, invoice_id, invoiced_at, created_at, created_by_membership_id, seller_membership_id, company_state_code,
		        place_of_supply, round_off_rule, token_receipt_id, token_payment_id, cancelled_at, cancel_prior_state, cancelled_by_membership_id, cancel_requested_at)
		   SELECT md5($1::text || 'o' || g)::uuid, md5($1::text || (CASE WHEN g % 2 = 0 THEN 0 ELSE 1 + (g / 2) % 4 END))::uuid, gen_random_uuid(), md5($1::text || 'c' || (g % 800))::uuid,
		          x.state, '[]'::jsonb, 1000, 0, 1000, g + 1,
		          CASE WHEN x.state = 'invoiced' THEN md5($1::text || 'inv' || g)::uuid END,
		          CASE WHEN x.state = 'invoiced' THEN now() - interval '1 day' END,
		          now() - (g || ' minutes')::interval, gen_random_uuid(), gen_random_uuid(), '29', '29', false,
		          CASE WHEN g % 12 = 0 AND (g / 12) % 5 IN (1, 2, 3) THEN md5($1::text || 'r' || g)::uuid END,
		          CASE WHEN g % 12 <> 0 AND g % 2 = 0 THEN gen_random_uuid() END,
		          CASE WHEN x.state = 'cancelled' THEN now() END, CASE WHEN x.state = 'cancelled' THEN 'quotation_approved' END,
		          CASE WHEN x.state = 'cancelled' THEN gen_random_uuid() END, CASE WHEN x.state = 'cancelled' THEN now() END
		   FROM generate_series(0, 29999) g
		   CROSS JOIN LATERAL (SELECT CASE
		          WHEN g % 12 <> 0 THEN CASE WHEN g % 2 = 0 THEN 'invoiced' ELSE 'quotation_approved' END
		          WHEN (g / 12) % 5 = 4 THEN CASE WHEN (g / 60) % 2 = 0 THEN 'quotation_approved' ELSE 'invoiced' END
		          ELSE (ARRAY['quotation_approved', 'token_paid', 'invoiced', 'cancelled'])[1 + (g / 12) % 5] END AS state) x`,
		// receipt g of company 0 (g even) or another and customer g % 800 of it (an even customer is company 0's); one in twelve
		// earmarked to the order g, pending, held, applied (nothing left on account), released with the order's cancel or released
		// with its own cancel by turns; one in a hundred of the others cancelled
		`INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, order_id,
		        earmark, earmark_reason, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id, reference)
		   SELECT md5($1::text || 'r' || g)::uuid, md5($1::text || (CASE WHEN g % 2 = 0 THEN 0 ELSE 1 + (g / 2) % 4 END))::uuid, g + 1, md5($1::text || 'c' || (g % 800))::uuid, 100 + (g * 37) % 5000,
		          (ARRAY['upi', 'neft', 'cash', 'imps'])[1 + g % 4],
		          current_date - (g % 300), CASE WHEN x.earmark = 'applied' THEN 0 ELSE 100 + (g * 37) % 5000 END,
		          CASE WHEN g % 12 = 0 THEN md5($1::text || 'o' || g)::uuid END,
		          x.earmark, x.reason,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN x.cancelled THEN now() END, CASE WHEN x.cancelled THEN 'entered twice' ELSE '' END,
		          CASE WHEN x.cancelled THEN gen_random_uuid() END,
		          CASE WHEN g % 7 = 0 THEN 'UTR-' || g ELSE '' END
		   FROM generate_series(0, 29999) g
		   CROSS JOIN LATERAL (SELECT
		          CASE WHEN g % 12 <> 0 THEN 'none' ELSE (ARRAY['pending', 'held', 'applied', 'released', 'released'])[1 + (g / 12) % 5] END AS earmark,
		          CASE WHEN g % 12 <> 0 THEN '' ELSE (ARRAY['', '', '', 'order_cancelled', 'receipt_cancelled'])[1 + (g / 12) % 5] END AS reason,
		          (g % 12 <> 0 AND g % 100 = 2) OR (g % 12 = 0 AND (g / 12) % 5 = 4) AS cancelled) x`,
		// one big customer (customer 56 of company 0) with 3,000 more receipts, sixty pages of the list, and one medium customer
		// (md5(seed || 'cmed')) with 600 more, twelve pages, both outside the rep's scope: a customer's page is cut from many rows,
		// the case a per-customer walk is for (a planner that estimated a handful of rows sorted them all)
		`INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, earmark,
		        earmark_reason, created_at, created_by_membership_id)
		   SELECT md5($1::text || 'big' || g)::uuid, md5($1::text || 0)::uuid, 30001 + g, md5($1::text || 'c' || 56)::uuid, 100 + (g * 53) % 5000, 'upi',
		          current_date - (g % 300), 100, 'none', '', now() - ((30000 + g) || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(0, 2999) g
		 UNION ALL
		   SELECT md5($1::text || 'med' || g)::uuid, md5($1::text || 0)::uuid, 33001 + g, md5($1::text || 'cmed')::uuid, 100 + (g * 53) % 5000, 'upi',
		          current_date - (g % 300), 100, 'none', '', now() - ((33000 + g) || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(0, 599) g`,
		// forty of the big customer's extra receipts are cancelled (the cancelled shape of a big customer reads some)
		`UPDATE orders.receipts SET on_account_paise = amount_paise, cancelled_at = now(), cancel_reason = 'entered twice', cancelled_by_membership_id = gen_random_uuid()
		   WHERE id IN (SELECT md5($1::text || 'big' || g)::uuid FROM generate_series(0, 2999) g WHERE g % 75 = 0)`,
		// a rep with 2,000 customers (ADR 0089 section 7, the scope past adapters.ScopeMaxCustomers): two receipts each, spread over the dates
		`INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, earmark,
		        earmark_reason, created_at, created_by_membership_id)
		   SELECT md5($1::text || 'sc' || g)::uuid, md5($1::text || 0)::uuid, 40001 + g, md5($1::text || 'sc' || (g % 2000))::uuid, 100 + (g * 41) % 5000, 'upi',
		          current_date - (g % 300), 100 + (g * 41) % 5000, 'none', '', now() - ((40000 + g) || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(0, 3999) g`,
		// the recorded order step of every receipt cancelled with an order choice: applied (the order went back), or failed
		// order_moved_on (the order was invoiced meanwhile)
		`INSERT INTO orders.receipt_order_effects (tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at, created_by_membership_id)
		   SELECT md5($1::text || (CASE WHEN g % 2 = 0 THEN 0 ELSE 1 + (g / 2) % 4 END))::uuid, md5($1::text || 'r' || g)::uuid, md5($1::text || 'o' || g)::uuid,
		          CASE WHEN (g / 60) % 2 = 0 THEN 'applied' ELSE 'failed' END, CASE WHEN (g / 60) % 2 = 0 THEN '' ELSE 'order_moved_on' END,
		          CASE WHEN (g / 60) % 2 = 0 THEN 'quotation_approved' ELSE 'invoiced' END, now(), gen_random_uuid()
		   FROM generate_series(0, 29999) g WHERE g % 12 = 0 AND (g / 12) % 5 = 4`,
		`ANALYZE orders.orders`,
		`VACUUM (ANALYZE) orders.receipts`, // the UPDATE above left dead index entries; the gate counts every entry a walk reads, dead ones too
		`ANALYZE orders.receipt_order_effects`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{seed}
		}
		_, err := owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	pgtest.Seeded(t, owner, "orders.orders", "orders.receipt_order_effects") // the seed above analysed them
	pgtest.SeedTail(t, owner, tail, "orders.receipts")                       // and analysed

	tid := tenant.ID(pgtest.Company(seed, 0))
	// the gate's company holds enough for ADR 0089 section 7, the cancelled ones inside it
	var inCompany, cancelledInCompany, rare int
	require.NoError(t, owner.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE cancelled_at IS NOT NULL), count(*) FILTER (WHERE status IN ('cancelled', 'pending', 'held'))
		FROM orders.receipts WHERE tenant_id = $1`, tid.String()).Scan(&inCompany, &cancelledInCompany, &rare))
	require.GreaterOrEqual(t, inCompany, 10_000, "the gated company holds at least 10,000 receipts")
	require.Greater(t, cancelledInCompany, 50, "the gated company holds cancelled receipts for the cancelled shape to read")
	require.Less(t, rare*10, inCompany, "cancelled, pending and held are rare in the gated company")
	var customer, mediumCustomer, bigCustomer, orderID string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'c' || 6)::uuid::text, md5($1::text || 'cmed')::uuid::text, md5($1::text || 'c' || 56)::uuid::text, md5($1::text || 'o' || 60)::uuid::text`, seed).
		Scan(&customer, &mediumCustomer, &bigCustomer, &orderID))
	var orderCustomer string // the customer of a receipt the order holds: the row that asks for the order's receipts of that customer matches
	require.NoError(t, owner.QueryRow(ctx, `SELECT customer_lead_id::text FROM orders.receipts WHERE tenant_id = $1 AND order_id = $2 LIMIT 1`, tid.String(), orderID).Scan(&orderCustomer))
	rows, err := owner.Query(ctx, `SELECT md5($1::text || 'c' || (6 + 2 * k))::uuid::text FROM generate_series(0, 9) k`, seed)
	require.NoError(t, err)
	scope, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	rows2, err := owner.Query(ctx, `SELECT md5($1::text || 'sc' || k)::uuid::text FROM generate_series(0, 1999) k`, seed)
	require.NoError(t, err)
	bigScope, err := pgx.CollectRows(rows2, pgx.RowTo[string]) // a rep's 2,000 customers: read in chunks of the most one statement walks
	require.NoError(t, err)
	atTheMost := bigScope[:query.MaxReceiptSearchCustomers] // the most customers a typed name may match
	byNumber, byReference := "rct-3901", "UTR-3920"         // one receipt of the seeded company each: its number, its reference
	inScope := "rct-3207"                                   // receipt 3206 of the seeded company: customer 3206 % 800 = 6, the first of the rep's scope
	names := []string{customer, scope[1]}                   // the customers whose name matched the typed text
	day := time.Now().UTC().Truncate(24 * time.Hour)

	for _, s := range []struct {
		name, statement, index, rare, customerIndex, orderIndex, keyset, scopeStatement string
		desc                                                                            bool
		later                                                                           map[string]any
	}{
		{"date:desc", "WalkReceiptsByDateDesc", "idx_orders_receipts_tenant_date", "idx_orders_receipts_rare_date", "idx_orders_receipts_customer_date", "idx_orders_receipts_order_date", "ROW(received_on, id) <", "ListReceiptKeysOfScopeByDateDesc", true,
			map[string]any{"cursor_date": day.AddDate(0, 0, -100), "cursor_id": uuid.NewString()}},
		{"date:asc", "WalkReceiptsByDateAsc", "idx_orders_receipts_tenant_date", "idx_orders_receipts_rare_date", "idx_orders_receipts_customer_date", "idx_orders_receipts_order_date", "ROW(received_on, id) >", "ListReceiptKeysOfScopeByDateAsc", false,
			map[string]any{"cursor_date": day.AddDate(0, 0, -100), "cursor_id": uuid.NewString()}},
		{"amount:desc", "WalkReceiptsByAmountDesc", "idx_orders_receipts_tenant_amount", "idx_orders_receipts_rare_amount", "idx_orders_receipts_customer_amount", "idx_orders_receipts_order_amount", "ROW(amount_paise, id) <", "ListReceiptKeysOfScopeByAmountDesc", true,
			map[string]any{"cursor_num": 2_500, "cursor_id": uuid.NewString()}},
		{"amount:asc", "WalkReceiptsByAmountAsc", "idx_orders_receipts_tenant_amount", "idx_orders_receipts_rare_amount", "idx_orders_receipts_customer_amount", "idx_orders_receipts_order_amount", "ROW(amount_paise, id) >", "ListReceiptKeysOfScopeByAmountAsc", false,
			map[string]any{"cursor_num": 2_500, "cursor_id": uuid.NewString()}},
	} {
		amount := strings.Contains(s.name, "amount")
		// base binds the walk's arguments at their neutral value; a row sets what it asks for. has_residual is what the reader computes: any filter
		// the index does not serve (the date range is the index's own on a date sort; a customer is the index's own on a customer's walk)
		base := func(set map[string]any) map[string]any {
			out := map[string]any{"walk_tenant": tid.String(), "walk": "all", "restrict_leads": false, "lead_ids": []string{}, "methods": []string{}, "statuses": []string{},
				"searching": false, "search_lead_ids": []string{}, "number_prefix": "", "reference_prefix": "", "scan_budget": pagination.ScanBudget, "page_size": 51,
				"cursor_date": pagination.FirstPageTime(s.desc), "cursor_num": pagination.FirstPageNum(s.desc), "cursor_id": uuid.Max.String()}
			if !s.desc {
				out["cursor_id"] = uuid.Nil.String()
			}
			maps.Copy(out, set)
			_, dated := out["received_from"]
			_, customer := out["customer"]
			out["has_residual"] = len(out["statuses"].([]string)) > 0 || len(out["methods"].([]string)) > 0 || out["restrict_leads"] == true || out["searching"] == true ||
				(amount && dated) || (out["walk"] == "order" && customer)
			return out
		}
		var rows []pgtest.SortGateRow
		// add is one row of the gate: the walk of an index, held to the scan budget and to its own step count. A walk with no residual is held to its
		// page (page_size: a page and its look-ahead row), whatever budget it may spend; a row whose seed spends the budget proves the seed reaches it,
		// and one whose seed matches proves the walk found something within it (matched, not the row it stopped at).
		add := func(name, index string, set map[string]any, spends bool) {
			named := base(set)
			budget := named["scan_budget"].(int)
			r := pgtest.SortGateRow{Name: s.name + "/" + name, Statement: pgtest.ShippedStatement(t, "sql/receipts.sql", s.statement), Named: named, Tenant: tid.String(),
				Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{index}, ScanBudget: budget, StepsColumn: "scanned",
				PlanChecks: []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, _ pgtest.PlanMode, plan string) {
					t.Helper()
					found := false
					pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
						found = found || (n.IndexName == index && strings.Contains(n.IndexCond, s.keyset))
					})
					if !found {
						t.Errorf("%q is in no Index Cond of %s (it would be read as a Filter):\n%s", s.keyset, index, plan)
					}
				}}}
			if named["has_residual"] == false {
				r.PageReads = named["page_size"].(int)
			}
			if spends {
				r.ScanAtLeast = budget
			} else {
				r.MinMatched = 1
			}
			rows = append(rows, r)
		}
		half := map[string]any{"received_from": day.AddDate(0, 0, -150), "received_to": day}
		ofCustomer := func(id string, set map[string]any) map[string]any {
			return mergeArgs(set, map[string]any{"walk": "customer", "customer": id})
		}
		ofScope := func(ids []string, set map[string]any) map[string]any {
			return mergeArgs(set, map[string]any{"restrict_leads": true, "lead_ids": ids})
		}
		text := func(q string, ids []string, set map[string]any) map[string]any {
			return mergeArgs(set, map[string]any{"searching": true, "number_prefix": strings.ToUpper(q), "reference_prefix": strings.ToLower(q), "search_lead_ids": ids})
		}
		// the company's list and an order's: one walk of the sort's index; a rare status asked alone reads the rare index in the same order
		add("the company's list as it opens", s.index, nil, false)
		add("a later page", s.index, s.later, false)
		add("cancelled ones", s.rare, map[string]any{"walk": "rare", "statuses": []string{"cancelled"}}, false)
		add("pending and held", s.rare, map[string]any{"walk": "rare", "statuses": []string{"pending", "held"}}, false)
		add("cancelled and applied", s.index, map[string]any{"statuses": []string{"cancelled", "applied"}}, false)
		add("unapplied and partly applied", s.index, map[string]any{"statuses": []string{"unapplied", "partly_applied"}}, false)
		add("one method", s.index, map[string]any{"methods": []string{"cash"}}, false)
		add("half the year's receipts", s.index, half, false)
		add("one order", s.orderIndex, map[string]any{"walk": "order", "for_order": orderID}, false)
		add("one order and its customer", s.orderIndex, map[string]any{"walk": "order", "for_order": orderID, "customer": orderCustomer}, false)
		// a customer's: a walk of the customer index whatever its size
		add("a small customer", s.customerIndex, ofCustomer(customer, nil), false)
		add("a medium customer", s.customerIndex, ofCustomer(mediumCustomer, nil), false)
		add("the big customer", s.customerIndex, ofCustomer(bigCustomer, nil), false)
		add("the big customer's later page", s.customerIndex, ofCustomer(bigCustomer, s.later), false)
		add("the big customer's cancelled ones", s.customerIndex, ofCustomer(bigCustomer, map[string]any{"statuses": []string{"cancelled"}}), true)
		// a rep's scope: the caller's customers are a residual of the company's walk, however many they are
		add("a rep's scope", s.index, ofScope(scope, nil), true)
		add("a rep's scope and the big customer", s.index, ofScope(append(slices.Clone(scope), bigCustomer), nil), false)
		add("a rep's scope, one method, half the year", s.index, ofScope(scope, mergeArgs(half, map[string]any{"methods": []string{"cash"}})), true)
		add("a rep's scope of 2,000 customers", s.index, ofScope(bigScope, nil), false)
		// the scope read per customer (a scope of at most query.MaxReceiptSearchCustomers paying customers, ScopeMaxCustomers): each customer's walk
		// runs on the customer's own index, with the whole budget when no residual drops its rows and an equal share of it (1,000 over the customers)
		// when one does; the scope past the threshold is the company's walk with the scope as a residual
		add("a rep's scope at the threshold, past it (201 customers)", s.index, ofScope(bigScope[:adapters.ScopeMaxCustomers+1], nil), false)
		add("a rep's customer, a residual and its share of the budget at the threshold (200 customers)", s.customerIndex,
			ofCustomer(bigCustomer, map[string]any{"methods": []string{"no-such-method"}, "scan_budget": pagination.ScanBudget / adapters.ScopeMaxCustomers}), true)
		// a typed text: the number and reference prefixes and the customers matched by name are one residual of the company's walk
		add("a number", s.index, text(byNumber, nil, nil), true)
		add("a number prefix as broad as the company (a typed \"rct-\")", s.index, text("rct-", nil, nil), false)
		add("a broad number prefix and a rare customer's name", s.index, text("rct-", []string{customer}, nil), false)
		add("a reference", s.index, text(byReference, nil, nil), true)
		add("customers by name", s.index, text("sharma", names, nil), true)
		add("customers by name, the big one among them", s.index, text("sharma", append(slices.Clone(names), bigCustomer), nil), false)
		add("customers by name, at the most customers a name may match (query.MaxReceiptSearchCustomers)", s.index, text("sharma", atTheMost, nil), false)
		add("a number within a rep's scope", s.index, text(inScope, nil, ofScope(scope, nil)), true)
		add("a text that matches nothing", s.index, text("zz-nothing", nil, nil), true)
		// the rows of a page are read by id, the order and the receipt's effect by probes of their unique keys
		ids := make([]string, 51)
		for i := range ids {
			ids[i] = uuid.NewString()
		}
		byID := pgtest.SortGateRow{Name: s.name + "/the page's rows by id", Statement: pgtest.ShippedStatement(t, "sql/receipts.sql", "ListReceiptsByIDs"),
			Named: map[string]any{"tenant_id": tid.String(), "ids": ids}, Tenant: tid.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"receipts_pkey", "orders_pkey", "receipt_order_effects_pkey"}, PlanChecks: []func(testing.TB, pgtest.PlanMode, string){factProbes(t)}}
		walkRows := slices.Clone(rows) // every walk row, for the generic Seq Scan check; the rows below plan their own statements
		rows = append(rows, byID)
		// a rep's scope with no filter, in ONE statement (review I2-b): a LATERAL of each paying customer's own index under a LIMIT of the rows asked for,
		// cut by its own ORDER BY ... LIMIT; at most customers x 51 index entries, however large the company, the most customers the code allows (ScopeMergeEntries / 51)
		scopeArgs := func(customers []string, limit int) map[string]any {
			a := map[string]any{"tenant_id": tid.String(), "lead_ids": customers, "row_limit": limit, "cursor_date": pagination.FirstPageTime(s.desc), "cursor_num": pagination.FirstPageNum(s.desc), "cursor_id": uuid.Max.String()}
			if !s.desc {
				a["cursor_id"] = uuid.Nil.String()
			}
			return a
		}
		mergedRow := func(name string, customers []string, limit int) pgtest.SortGateRow {
			merged := &pgtest.MergedWalks{Parties: len(customers), MaxParties: adapters.ScopeMergeEntries / limit}
			if limit != 51 {
				merged.RowLimit = limit
			}
			return pgtest.SortGateRow{Name: s.name + "/" + name, Statement: pgtest.ShippedStatement(t, "sql/receipts.sql", s.scopeStatement), Named: scopeArgs(customers, limit), Tenant: tid.String(),
				Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}, WantIndexes: []string{s.customerIndex}, WantSorts: 1, SortBound: "each customer's page, merged and cut",
				Merged: merged, MinRows: min(limit, 51), StaleStatsOK: "a LIMIT of each customer's own index reads the same entries under any statistics"}
		}
		rows = append(rows, mergedRow("a scope in one statement (10 customers)", scope, 51),
			mergedRow("a scope in one statement at the most customers (200: 200 x 51 = ScopeMergeEntries)", bigScope[:adapters.ScopeMaxCustomers], 51),
			mergedRow("a scope in one statement at the largest page (50 customers x 201 rows = ScopeMergeEntries, a page of 200)", bigScope[:adapters.ScopeMergeEntries/201], 201))
		// the scope's reduction: its paying customers among its leads, one probe of the customer index a lead, stopped at one more than the most it may have
		const probed = "idx_orders_receipts_customer_amount"
		leadsOf := func(paying []string, prospects int) []string {
			out := slices.Clone(paying)
			for range prospects {
				out = append(out, uuid.NewString())
			}
			return out
		}
		reduce := func(name string, leads []string, minRows int, loops pgtest.LoopBound) pgtest.SortGateRow {
			return pgtest.SortGateRow{Name: s.name + "/" + name, Statement: pgtest.ShippedStatement(t, "sql/receipts.sql", "ListReceiptCustomersOfScope"),
				Named: map[string]any{"tenant_id": tid.String(), "lead_ids": leads, "max_customers": adapters.ScopeMaxCustomers + 1, "scan_budget": adapters.ScopeLeadProbes}, Tenant: tid.String(),
				Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic}, WantIndexes: []string{"idx_orders_receipts_customer_amount"}, MinRows: minRows,
				// an empty probe reads nothing, so the reads cannot count the probes: the loops of the probe node do
				ScanBudget: adapters.ScopeLeadProbes, Loops: &loops}
		}
		rows = append(rows, reduce("the scope's customers (10 of 2,000 leads)", leadsOf(scope, 1990), len(scope), pgtest.LoopBound{Index: probed, AtMost: adapters.ScopeLeadProbes}),
			reduce("the scope's customers, stopped at one more than the most (2,000 customers)", bigScope, adapters.ScopeMaxCustomers+1, pgtest.LoopBound{Index: probed, AtMost: adapters.ScopeLeadProbes}),
			// more leads than the reduction examines, none of them a customer: it probes exactly ScopeLeadProbes of them (the Go guard never sends it more, so the
			// statement's own bound is proved here, under custom and generic plans)
			reduce("the scope's customers, 2,500 leads that never paid: the first 2,000 are probed", leadsOf(nil, 2500), 0, pgtest.LoopBound{Index: probed, Exactly: adapters.ScopeLeadProbes}))
		t.Run(s.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			pgtest.SortGate(t, ordersPool(t), rows)
			requireGenericPlansReadByKey(t, tid.String(), []pgtest.SortGateRow{byID})
			requireNoSeqScanUnderGenericPlans(t, tid.String(), walkRows)
		})
	}

	// Task 13 review M2: the order read's failed receipt effects (ListFailedReceiptEffectsByOrder, on every order read and
	// write answer for a payments.read holder) read the order's effects through idx_orders_receipt_order_effects_order and
	// each one's receipt number by a probe of the receipts' primary key and its dismissal (a notice dismissed is left out) by a probe
	// of the dismissals' primary key, under custom and generic plans; never a Seq Scan.
	t.Run("an order's failed receipt effects", func(t *testing.T) { // arch-test:serial — shares one seeded company
		var failedOn string
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'o' || 108)::uuid::text`, seed).Scan(&failedOn))
		var failed int
		require.NoError(t, owner.QueryRow(ctx, `SELECT count(*) FROM orders.receipt_order_effects WHERE tenant_id = $1 AND order_id = $2 AND status = 'failed'`,
			tid.String(), failedOn).Scan(&failed))
		require.Equal(t, 1, failed, "the seed's order 108 has a failed effect")
		st := pgtest.ShippedStatement(t, "sql/receipt_order_effects.sql", "ListFailedReceiptEffectsByOrder")
		receipts := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.receipts", "id")
		for mode, plan := range st.PlanBoth(t, ordersPool(t), tid.String(), st.Args(t, nil, map[string]any{"tenant_id": tid.String(), "order_id": failedOn})...) {
			require.Equal(t, []string{"idx_orders_receipt_order_effects_order", "receipt_effect_dismissals_pkey", "receipts_pkey"}, pgtest.IndexNames(plan), "%s:\n%s", mode, plan)
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				require.NotEqual(t, "Seq Scan", n.NodeType, "%s scans %s:\n%s", mode, n.Relation, plan)
			})
			receipts.RequireProbes(t, plan, mode+": the receipt's number")
		}
	})
}

// mergeArgs is set with more laid over it (a nil set is none).
func mergeArgs(set, more map[string]any) map[string]any {
	out := maps.Clone(set)
	if out == nil {
		out = map[string]any{}
	}
	maps.Copy(out, more)
	return out
}

// factProbes requires every read of a row's two facts to be a probe of a unique key: the order (its primary key) and the receipt's
// order effect (its primary key), under each plan the row is gated by.
func factProbes(t *testing.T) func(testing.TB, pgtest.PlanMode, string) {
	t.Helper()
	orders := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.orders", "id")
	effects := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.receipt_order_effects", "receipt_id")
	return func(t testing.TB, mode pgtest.PlanMode, plan string) {
		t.Helper()
		orders.RequireProbes(t, plan, string(mode)+": the order")
		effects.RequireProbes(t, plan, string(mode)+": the order effect")
	}
}

// requireGenericPlansReadByKey plans each row's statement generically too (a cached plan a reader that did not force custom plans would
// settle on): it never scans a table, and reads the order and the receipt's effect by probes of their unique keys.
func requireGenericPlansReadByKey(t *testing.T, tenantID string, rows []pgtest.SortGateRow) {
	t.Helper()
	probes := factProbes(t)
	for _, row := range rows {
		t.Run(row.Name+" (generic)", func(t *testing.T) {
			t.Parallel()
			plan := row.Statement.PlanBoth(t, ordersPool(t), tenantID, row.Statement.Args(t, row.Positional, row.Named)...)["generic"]
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				require.NotEqual(t, "Seq Scan", n.NodeType, "the generic plan scans %s:\n%s", n.Relation, plan)
			})
			probes(t, pgtest.Generic, plan)
		})
	}
}

// requireNoSeqScanUnderGenericPlans plans each walk row's statement generically too (the plan a cached statement settles on when a reader does not
// force custom plans): it never scans a table, whatever the arguments. The walk's seek is a recursive LIMIT 1 on an ordered index, and no
// statistics should turn it into a scan.
func requireNoSeqScanUnderGenericPlans(t *testing.T, tenantID string, rows []pgtest.SortGateRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.Name+" (generic, no Seq Scan)", func(t *testing.T) {
			t.Parallel()
			plan := row.Statement.PlanBoth(t, ordersPool(t), tenantID, row.Statement.Args(t, row.Positional, row.Named)...)["generic"]
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				require.NotEqual(t, "Seq Scan", n.NodeType, "the generic plan scans %s:\n%s", n.Relation, plan)
			})
		})
	}
}
