//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the companies are seeded by bulk statements as the schema owner,
// on t.Context().
// arch-test:raw-sql-justified — seeds 30,000 receipts, their 30,000 orders, the effects of the cancelled ones and a tail
// of 5,000 small companies in bulk statements as the schema owner (foreign keys off: the plan, not the order graph, is
// under test) for realistic statistics.

package adapters_test

import (
	"context"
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

// Task 13: the receipts list (ListReceiptsPage) reads each filter shape through its own index. Five companies of 6,000
// receipts each over 800 customers (a third earmarked to an order of the company, every kind of earmark, one in fifty
// of the others cancelled), with 6,000 orders each (an order holds its token receipt) and the recorded order steps of the
// cancels, beside a tail of 5,000 small companies, so one company, one customer or one order is a small part of each
// table, as in production. The reader plans custom ([pg.Transactor.JoinTxPgxTenantCustomPlans]; the mode is pinned by
// TestListReaders_PlanCustom): a custom plan folds the neutral arms, so the company's list (the first page and a later
// one) walks idx_orders_receipts_tenant_created, a customer's _customer_created and an order's _order, each in order with
// the keyset in its Index Cond and no sort; a rep's scope (several customers) reads _customer_created and sorts what it
// returns, bounded by the scope's rows (no index orders several customers' rows by date). The two facts a row carries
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
		// order g of company g % 5, holding the receipt g as its token when that receipt is earmarked to it
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise,
		        grand_total_paise, number_seq, invoice_id, invoiced_at, created_at, created_by_membership_id, seller_membership_id, company_state_code,
		        place_of_supply, round_off_rule, token_receipt_id)
		   SELECT md5($1::text || 'o' || g)::uuid, md5($1::text || (g % 5))::uuid, gen_random_uuid(), md5($1::text || 'c' || (g % 800))::uuid,
		          CASE WHEN g % 2 = 0 THEN 'invoiced' ELSE 'token_paid' END, '[]'::jsonb, 1000, 0, 1000, g + 1,
		          CASE WHEN g % 2 = 0 THEN md5($1::text || 'inv' || g)::uuid END, CASE WHEN g % 2 = 0 THEN now() - interval '1 day' END,
		          now() - (g || ' minutes')::interval, gen_random_uuid(), gen_random_uuid(), '29', '29', false,
		          CASE WHEN g % 3 = 0 THEN md5($1::text || 'r' || g)::uuid END
		   FROM generate_series(0, 29999) g`,
		// receipt g of company g % 5 and customer g % 800 of it; one in three earmarked to the order g, pending, held, applied
		// or released by turns; one in fifty of the others cancelled
		`INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise, order_id,
		        earmark, earmark_reason, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
		   SELECT md5($1::text || 'r' || g)::uuid, md5($1::text || (g % 5))::uuid, g + 1, md5($1::text || 'c' || (g % 800))::uuid, 100, 'upi',
		          current_date - (g % 300), 100,
		          CASE WHEN g % 3 = 0 THEN md5($1::text || 'o' || g)::uuid END,
		          CASE WHEN g % 3 <> 0 THEN 'none' ELSE (ARRAY['pending', 'held', 'applied', 'released'])[1 + (g / 3) % 4] END,
		          CASE WHEN g % 3 = 0 AND (g / 3) % 4 = 3 THEN 'order_cancelled' ELSE '' END,
		          now() - (g || ' minutes')::interval, gen_random_uuid(),
		          CASE WHEN g % 50 = 1 AND g % 3 <> 0 THEN now() END, CASE WHEN g % 50 = 1 AND g % 3 <> 0 THEN 'entered twice' ELSE '' END,
		          CASE WHEN g % 50 = 1 AND g % 3 <> 0 THEN gen_random_uuid() END
		   FROM generate_series(0, 29999) g`,
		// the recorded order step of every released token (a cancel's or an order's), applied
		`INSERT INTO orders.receipt_order_effects (tenant_id, receipt_id, order_id, status, reason, order_state, occurred_at, created_by_membership_id)
		   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'r' || g)::uuid, md5($1::text || 'o' || g)::uuid, 'applied', '', 'quotation_approved',
		          now(), gen_random_uuid()
		   FROM generate_series(0, 29999) g WHERE g % 3 = 0 AND (g / 3) % 4 = 3`,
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
	var customer, orderID string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'c' || 5)::uuid::text, md5($1::text || 'o' || 15)::uuid::text`, seed).
		Scan(&customer, &orderID))
	rows, err := owner.Query(ctx, `SELECT md5($1::text || 'c' || (5 + 5 * k))::uuid::text FROM generate_series(0, 9) k`, seed)
	require.NoError(t, err)
	scope, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	later := pagination.Cursor{SortValue: time.Now().Add(-1000 * time.Minute), ID: uuid.NewString()}

	const keyset = "ROW(created_at, id) < ROW("
	probes := []string{"orders_pkey", "receipt_order_effects_pkey"}
	for _, c := range []struct {
		name   string
		filter query.ReceiptFilter
		cursor pagination.Cursor
		index  string
		sorts  bool
	}{
		{"the company's list as it opens", query.ReceiptFilter{}, pagination.Cursor{}, "tenant_created", false},
		{"a later page", query.ReceiptFilter{}, later, "tenant_created", false},
		{"one customer", query.ReceiptFilter{CustomerLeadID: customer}, pagination.Cursor{}, "customer_created", false},
		{"one order", query.ReceiptFilter{OrderID: orderID}, pagination.Cursor{}, "order", false},
		{"a rep's scope", query.ReceiptFilter{RestrictToLeads: true, LeadIDs: scope}, pagination.Cursor{}, "customer_created", true},
	} {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			params, err := adapters.ReceiptsPageParams(tid, c.filter, c.cursor, 51)
			require.NoError(t, err)
			plan := listPlan(t, tid, "sql/receipts.sql", "ListReceiptsPage", params)
			requireIndexWalk(t, plan, "idx_orders_receipts_"+c.index, keyset, c.sorts, probes...)
			requireFactProbes(t, plan, "custom "+c.name)

			st := pgtest.ShippedStatement(t, "sql/receipts.sql", "ListReceiptsPage")
			generic := st.PlanBoth(t, ordersPool(t), tid.String(), st.Args(t, nil, receiptsGenericArgs(tid, c.filter, params.CursorCreatedAt.Time))...)["generic"]
			pgtest.ParsePlan(t, generic).Walk(func(n pgtest.PlanNode) {
				require.NotEqual(t, "Seq Scan", n.NodeType, "generic %s scans %s:\n%s", c.name, n.Relation, generic)
			})
			requireFactProbes(t, generic, "generic "+c.name)
		})
	}
}

// receiptsGenericArgs are the statement's values as literals for a generic plan: a filter left out binds NULL.
func receiptsGenericArgs(tid tenant.ID, f query.ReceiptFilter, cursorAt time.Time) map[string]any {
	args := map[string]any{"tenant_id": tid.String(), "restrict_leads": f.RestrictToLeads, "lead_ids": append([]string{}, f.LeadIDs...),
		"cursor_created_at": cursorAt, "cursor_id": uuid.Max.String(), "row_limit": 51}
	if f.CustomerLeadID != "" {
		args["customer_lead_id"] = f.CustomerLeadID
	}
	if f.OrderID != "" {
		args["order_id"] = f.OrderID
	}
	return args
}

// requireFactProbes requires every read of a row's two facts to be a probe of a unique key: the order (its primary
// key) and the receipt's order effect (its primary key).
func requireFactProbes(t *testing.T, plan, what string) {
	t.Helper()
	pgtest.UniqueKeysWith(t, ordersPool(t), "orders.orders", "id").RequireProbes(t, plan, what+": the order")
	pgtest.UniqueKeysWith(t, ordersPool(t), "orders.receipt_order_effects", "receipt_id").RequireProbes(t, plan, what+": the order effect")
}
