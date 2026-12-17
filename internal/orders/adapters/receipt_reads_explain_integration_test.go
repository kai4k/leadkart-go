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
)

// Task 13: the receipts list (ListReceiptsPage) reads each filter shape through its own index. Five companies of 6,000
// receipts each over 800 customers (a third earmarked to an order of the company, every earmark beside its order in the state
// production reaches it in, one in fifty of the others cancelled), with 6,000 orders each and the recorded order steps of
// the receipt cancels, beside a tail of 5,000 small companies, so one company, one customer or one order is a small part of each
// table, as in production. The reader plans custom ([pg.Transactor.JoinTxPgxTenantCustomPlans]; the mode is pinned by
// TestListReaders_PlanCustom): a custom plan folds the neutral arms, so the company's list (the first page and a later
// one) walks idx_orders_receipts_tenant_created, a customer's _customer_created and an order's _order, each in order with
// the keyset in its Index Cond and no sort; a rep's scope (several customers) reads _customer_created and sorts what it
// returns, bounded by the scope's rows (no index orders several customers' rows by date); a rep on one customer's or one
// order's page reads that customer's or order's index, the scope a filter. The two facts a row carries
// are a probe each of a primary key (the order's, the effect's), never a scan. Under a generic plan (the arms cannot
// fold) no shape scans the receipts and the facts are still probes. Never a Seq Scan.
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
		// order g of company g % 5. One in three is the order the receipt g is earmarked to, in the state that receipt's
		// earmark is reached in (the earmark below, by (g / 15) % 5): pending, the order has not answered (quotation_approved,
		// no token); held, the order took it as its token (token_paid); applied, its invoice's money step applied it
		// (invoiced); released order_cancelled, the order was cancelled with it (cancelled, keeping its ref); released
		// receipt_cancelled, the receipt was cancelled with an order choice: the order went back (quotation_approved) or had
		// moved on (invoiced, the step failed), its ref dropped either way. The others never had a receipt for them:
		// quotation_approved, or invoiced with a cleared cheque's line as their token.
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise,
		        grand_total_paise, number_seq, invoice_id, invoiced_at, created_at, created_by_membership_id, seller_membership_id, company_state_code,
		        place_of_supply, round_off_rule, token_receipt_id, token_payment_id)
		   SELECT md5($1::text || 'o' || g)::uuid, md5($1::text || (g % 5))::uuid, gen_random_uuid(), md5($1::text || 'c' || (g % 800))::uuid,
		          x.state, '[]'::jsonb, 1000, 0, 1000, g + 1,
		          CASE WHEN x.state = 'invoiced' THEN md5($1::text || 'inv' || g)::uuid END,
		          CASE WHEN x.state = 'invoiced' THEN now() - interval '1 day' END,
		          now() - (g || ' minutes')::interval, gen_random_uuid(), gen_random_uuid(), '29', '29', false,
		          CASE WHEN g % 3 = 0 AND (g / 15) % 5 IN (1, 2, 3) THEN md5($1::text || 'r' || g)::uuid END,
		          CASE WHEN g % 3 <> 0 AND g % 2 = 0 THEN gen_random_uuid() END
		   FROM generate_series(0, 29999) g
		   CROSS JOIN LATERAL (SELECT CASE
		          WHEN g % 3 <> 0 THEN CASE WHEN g % 2 = 0 THEN 'invoiced' ELSE 'quotation_approved' END
		          WHEN (g / 15) % 5 = 4 THEN CASE WHEN (g / 75) % 2 = 0 THEN 'quotation_approved' ELSE 'invoiced' END
		          ELSE (ARRAY['quotation_approved', 'token_paid', 'invoiced', 'cancelled'])[1 + (g / 15) % 5] END AS state) x`,
		// receipt g of company g % 5 and customer g % 800 of it; one in three earmarked to the order g, pending, held,
		// applied (nothing left on account), released with the order's cancel or released with its own cancel by turns; one
		// in fifty of the others cancelled
		`INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, order_id,
		        earmark, earmark_reason, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id, reference)
		   SELECT md5($1::text || 'r' || g)::uuid, md5($1::text || (g % 5))::uuid, g + 1, md5($1::text || 'c' || (g % 800))::uuid, 100 + (g * 37) % 5000,
		          (ARRAY['upi', 'neft', 'cash', 'imps'])[1 + g % 4],
		          current_date - (g % 300), CASE WHEN x.earmark = 'applied' THEN 0 ELSE 100 + (g * 37) % 5000 END,
		          CASE WHEN g % 3 = 0 THEN md5($1::text || 'o' || g)::uuid END,
		          x.earmark, x.reason,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN x.cancelled THEN now() END, CASE WHEN x.cancelled THEN 'entered twice' ELSE '' END,
		          CASE WHEN x.cancelled THEN gen_random_uuid() END,
		          CASE WHEN g % 7 = 0 THEN 'UTR-' || g ELSE '' END
		   FROM generate_series(0, 29999) g
		   CROSS JOIN LATERAL (SELECT
		          CASE WHEN g % 3 <> 0 THEN 'none' ELSE (ARRAY['pending', 'held', 'applied', 'released', 'released'])[1 + (g / 15) % 5] END AS earmark,
		          CASE WHEN g % 3 <> 0 THEN '' ELSE (ARRAY['', '', '', 'order_cancelled', 'receipt_cancelled'])[1 + (g / 15) % 5] END AS reason,
		          (g % 3 <> 0 AND g % 50 = 1) OR (g % 3 = 0 AND (g / 15) % 5 = 4) AS cancelled) x`,
		// one large customer (customer 55 of company 0, outside the rep's scope, which already holds its 37): 3,000 more, sixty pages of
		// the list, so the customer's page is cut from many rows, the case its index orders for. Without them a customer
		// held less than a page and the planner, estimating a handful of rows, sometimes chose a bitmap scan and a sort of
		// them (a third of the runs).
		`INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, earmark,
		        earmark_reason, created_at, created_by_membership_id)
		   SELECT md5($1::text || 'big' || g)::uuid, md5($1::text || 0)::uuid, 30001 + g, md5($1::text || 'c' || 55)::uuid, 100, 'upi',
		          current_date - (g % 300), 100, 'none', '', now() - ((30000 + g) || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(0, 2999) g`,
		// the recorded order step of every receipt cancelled with an order choice: applied (the order went back), or failed
		// order_moved_on (the order was invoiced meanwhile)
		`INSERT INTO orders.receipt_order_effects (tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at, created_by_membership_id)
		   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'r' || g)::uuid, md5($1::text || 'o' || g)::uuid,
		          CASE WHEN (g / 75) % 2 = 0 THEN 'applied' ELSE 'failed' END, CASE WHEN (g / 75) % 2 = 0 THEN '' ELSE 'order_moved_on' END,
		          CASE WHEN (g / 75) % 2 = 0 THEN 'quotation_approved' ELSE 'invoiced' END, now(), gen_random_uuid()
		   FROM generate_series(0, 29999) g WHERE g % 3 = 0 AND (g / 15) % 5 = 4`,
		`ANALYZE orders.orders`,
		`ANALYZE orders.receipts`,
		`ANALYZE orders.receipt_order_effects`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{seed}
		}
		_, err := owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	pgtest.SeedTail(t, owner, tail, "orders.receipts") // and analysed

	tid := tenant.ID(pgtest.Company(seed, 0))
	var customer, bigCustomer, orderID string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'c' || 5)::uuid::text, md5($1::text || 'c' || 55)::uuid::text, md5($1::text || 'o' || 15)::uuid::text`, seed).
		Scan(&customer, &bigCustomer, &orderID))
	rows, err := owner.Query(ctx, `SELECT md5($1::text || 'c' || (5 + 5 * k))::uuid::text FROM generate_series(0, 9) k`, seed)
	require.NoError(t, err)
	scope, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	byNumber, byReference := "rct-3901", "UTR-3920" // one receipt of the seeded company each: its number, its reference
	names := []string{customer, scope[0]}           // the customers whose name matched the typed text
	day := time.Now().UTC().Truncate(24 * time.Hour)

	// The receipts list (ADR 0089): one statement per offered sort, each read through its own index, the keyset in its Index
	// Cond. A filter an index serves reads that index in the sort's order; a customer, an order or a rep's scope read the index
	// of that filter and sort what it returns (no index orders a customer's rows by the receipt's date or amount), bounded by
	// the customer's, the order's or the scope's receipts; a status, a method and a search are residual or read their own
	// index and sort the matches. The two facts a row carries are a probe each of a primary key (the order's, the effect's),
	// never a scan. The reader plans custom (TestListReaders_PlanCustom): the arms fold.
	probes := []string{"orders_pkey", "receipt_order_effects_pkey"}
	type shape struct {
		name    string
		args    map[string]any
		indexes []string // besides the probes
		sorts   int
		bound   string
	}
	base := func(desc bool, name string, set map[string]any) map[string]any {
		out := map[string]any{"tenant_id": tid.String(), "restrict_leads": false, "lead_ids": []string{}, "methods": []string{}, "statuses": []string{},
			"searching": false, "number_prefix": "", "reference_prefix": "", "search_lead_ids": nil, "row_limit": 51,
			"cursor_date": pagination.FirstPageTime(desc), "cursor_num": pagination.FirstPageNum(desc), "cursor_id": uuid.Max.String()}
		if !desc {
			out["cursor_id"] = uuid.Nil.String()
		}
		maps.Copy(out, set)
		return out
	}
	// A text search is an OR of three arms (number, reference, customers): a bitmap over their indexes, then one sort of the few matches.
	searchIndexes := []string{"idx_orders_receipts_customer_created", "idx_orders_receipts_tenant_number", "idx_orders_receipts_tenant_reference"}
	for _, s := range []struct {
		name, statement, index string
		desc                   bool
		later                  map[string]any
	}{
		{"date:desc", "ListReceiptsByDateDesc", "idx_orders_receipts_tenant_date", true, map[string]any{"cursor_date": day.AddDate(0, 0, -100), "cursor_id": uuid.NewString()}},
		{"date:asc", "ListReceiptsByDateAsc", "idx_orders_receipts_tenant_date", false, map[string]any{"cursor_date": day.AddDate(0, 0, -100), "cursor_id": uuid.NewString()}},
		{"amount:desc", "ListReceiptsByAmountDesc", "idx_orders_receipts_tenant_amount", true, map[string]any{"cursor_num": 2_500, "cursor_id": uuid.NewString()}},
		{"amount:asc", "ListReceiptsByAmountAsc", "idx_orders_receipts_tenant_amount", false, map[string]any{"cursor_num": 2_500, "cursor_id": uuid.NewString()}},
	} {
		st := pgtest.ShippedStatement(t, "sql/receipts.sql", s.statement)
		var rows []pgtest.SortGateRow
		for _, c := range []shape{
			{"the company's list as it opens", base(s.desc, "", nil), []string{s.index}, 0, ""},
			{"a later page", base(s.desc, "", s.later), []string{s.index}, 0, ""},
			{"one customer", base(s.desc, "", map[string]any{"customer_lead_id": customer}), []string{"idx_orders_receipts_customer_created"}, 1, "one customer's receipts"},
			{"one order", base(s.desc, "", map[string]any{"order_id": orderID}), []string{"idx_orders_receipts_order"}, 1, "one order's receipts"},
			{"a rep's scope", base(s.desc, "", map[string]any{"restrict_leads": true, "lead_ids": scope}), []string{"idx_orders_receipts_customer_created"}, 1, "the scope's receipts"},
			{"cancelled ones", base(s.desc, "", map[string]any{"statuses": []string{"cancelled"}}), []string{s.index}, 0, ""},
			{"unapplied and partly applied", base(s.desc, "", map[string]any{"statuses": []string{"unapplied", "partly_applied"}}), []string{s.index}, 0, ""},
			{"one method", base(s.desc, "", map[string]any{"methods": []string{"cash"}}), []string{s.index}, 0, ""},
			{"half the year's receipts", base(s.desc, "", map[string]any{"received_from": day.AddDate(0, 0, -150), "received_to": day}), []string{s.index}, 0, ""},
			{"a number", base(s.desc, "", map[string]any{"searching": true, "number_prefix": strings.ToUpper(byNumber), "reference_prefix": strings.ToLower(byNumber)}), searchIndexes, 1, "the receipts the text matches"},
			{"a reference", base(s.desc, "", map[string]any{"searching": true, "number_prefix": strings.ToUpper(byReference), "reference_prefix": strings.ToLower(byReference)}), searchIndexes, 1, "the receipts the text matches"},
			{"customers by name", base(s.desc, "", map[string]any{"searching": true, "number_prefix": "SHARMA", "reference_prefix": "sharma", "search_lead_ids": names}), searchIndexes, 1, "the receipts the text matches"},
		} {
			rows = append(rows, pgtest.SortGateRow{Name: s.name + "/" + c.name, Statement: st, Named: c.args, Tenant: tid.String(), Modes: []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: append(slices.Clone(c.indexes), probes...), WantSorts: c.sorts, SortBound: c.bound})
		}
		t.Run(s.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			pgtest.SortGate(t, ordersPool(t), rows)
		})
	}

	// Task 13 review M2: the order read's failed receipt effects (ListFailedReceiptEffectsByOrder, on every order read and
	// write answer for a payments.read holder) read the order's effects through idx_orders_receipt_order_effects_order and
	// each one's receipt number by a probe of the receipts' primary key and its dismissal (a notice dismissed is left out) by a probe
	// of the dismissals' primary key, under custom and generic plans; never a Seq Scan.
	t.Run("an order's failed receipt effects", func(t *testing.T) { // arch-test:serial — shares one seeded company
		var failedOn string
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'o' || 135)::uuid::text`, seed).Scan(&failedOn))
		var failed int
		require.NoError(t, owner.QueryRow(ctx, `SELECT count(*) FROM orders.receipt_order_effects WHERE tenant_id = $1 AND order_id = $2 AND status = 'failed'`,
			tid.String(), failedOn).Scan(&failed))
		require.Equal(t, 1, failed, "the seed's order 135 has a failed effect")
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
