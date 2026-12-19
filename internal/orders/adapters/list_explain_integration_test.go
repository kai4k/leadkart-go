//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the 58 companies are seeded by two bulk statements
// as the schema owner, on t.Context().
// arch-test:raw-sql-justified — seeds 232,000 orders and quotations in two statements as the schema owner (FK
// triggers off: the plan, not the quotation graph, is under test) for realistic statistics.

package adapters_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// The list readers plan custom: each reads in a transaction that sets plan_cache_mode =
// force_custom_plan for that transaction (seen here from the caller's transaction the read joins; the
// read's own transaction is pinned in internal/common/pg).
func TestListReaders_PlanCustom(t *testing.T) {
	pool := ordersPool(t)
	tr := pg.NewTransactor(pool)
	tid := tenant.ID(uuid.NewString())
	reads := map[string]func(ctx context.Context) error{
		"orders": func(ctx context.Context) error {
			_, err := adapters.NewOrderReader(pool, tr).ListOrders(ctx, tid, query.OrderListFilter{}, pagination.Cursor{}, 51)
			return err
		},
		"quotations": func(ctx context.Context) error {
			_, err := adapters.NewQuotationReader(pool, tr).ListQuotations(ctx, tid, query.QuotationListFilter{}, pagination.Cursor{}, 51)
			return err
		},
		"receivables": func(ctx context.Context) error {
			_, err := adapters.NewReceivableStore(pool, tr).ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 51)
			return err
		},
		"receipts": func(ctx context.Context) error {
			_, err := adapters.NewReceiptReader(pool, tr).ListReceiptsPage(ctx, tid, query.ReceiptFilter{}, listquery.Sort{Key: "date", Dir: listquery.Desc}, pagination.Cursor{}, 51)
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

// TestListPages_WalkTheirIndexes pins the plans of the order and quotation lists as the readers run them:
// the shipped catch-all statement, bound with the values the reader binds, planned custom (the mode the
// reader sets: a custom plan folds every neutral arm, so each filter reads its own index), exactly that
// index, with the keyset as an index boundary, never a Seq Scan. Every page of the whole company, a
// state or a placed range walks its index in order: no Sort. A customer, and a rep's scope (several
// customers), read the customer index and may sort what it returns, bounded by that customer's or that
// scope's rows: no index orders several customers' rows by date, and the planner multiplies the
// company's and the customer's selectivities (a customer belongs to one company), so it estimates one
// customer's orders at a few rows and reads them whole.
//
// Each shape is seeded to match many pages: that is the case a sort would cost (the company's history).
// A filter that matches less than a page is read and sorted whole by the planner's own choice (a bitmap
// read and a sort of a few dozen rows), which is cheap, so the gate does not pin it.
func TestListPages_WalkTheirIndexes(t *testing.T) {
	// Realistic statistics: 58 companies of 2,000 orders and 2,000 quotations each, in every state, a
	// hundred customers each beside one large customer (a tenth of the company's orders), so one company,
	// one state or one customer is a small part of each table, as in production, written as the schema
	// owner with the foreign keys off (the plan, not the quotation graph, is under test). The statistics
	// are gathered as the owner too: the application role does not own the tables, and PostgreSQL skips
	// its ANALYZE with only a warning. The rows go back after: the Home's plan gates share the tables.
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	seeded := pgtest.Rows{Where: "tenant_id IN (SELECT md5('lp' || g)::uuid FROM generate_series(0, 57) g)"}
	ordersRows, quotationRows := seeded, seeded
	ordersRows.Table, quotationRows.Table = "orders.orders", "orders.quotations"
	sharedPG.GiveBack(t, ordersRows, quotationRows)
	// company g % 58, created g minutes after 2026-01-01 (a company's rows 58 minutes apart over 80 days);
	// its large customer takes every tenth of its rows, the hundred others the rest
	const lead = `CASE WHEN (g / 58) % 10 = 0 THEN md5('big' || (g % 58)) ELSE md5('lc' || (g % 5800)) END::uuid`
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, created_at, created_by_membership_id,
			number_seq, seller_membership_id, company_state_code, place_of_supply, round_off_rule)
		 SELECT gen_random_uuid(), md5('lp' || (g % 58))::uuid, gen_random_uuid(), ` + lead + `,
		        (ARRAY['confirmed','packed','invoiced','delivered','complete'])[g % 5 + 1],
		        timestamptz '2026-01-01 00:00:00Z' + (g || ' minutes')::interval, gen_random_uuid(), g, gen_random_uuid(), '29', '29', false
		 FROM generate_series(1, 116000) g`,
		`INSERT INTO orders.quotations (id, tenant_id, customer_lead_id, state, created_at, created_by_membership_id, number_seq, grand_total_paise)
		 SELECT gen_random_uuid(), md5('lp' || (g % 58))::uuid, ` + lead + `,
		        (ARRAY['draft','approved','rejected'])[g % 3 + 1],
		        timestamptz '2026-01-01 00:00:00Z' + (g || ' minutes')::interval, gen_random_uuid(), g, g
		 FROM generate_series(1, 116000) g`,
		`ANALYZE orders.orders`,
		`ANALYZE orders.quotations`,
	} {
		if _, err := owner.Exec(t.Context(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	// the company lp1, its large customer, and five of its other customers (g % 5800 = 1, 59, 117, ...)
	var tidText, big string
	if err := owner.QueryRow(t.Context(), `SELECT md5('lp1')::uuid::text, md5('big1')::uuid::text`).Scan(&tidText, &big); err != nil {
		t.Fatalf("company ids: %v", err)
	}
	rows, err := owner.Query(t.Context(), `SELECT md5('lc' || (1 + 58 * k))::uuid::text FROM generate_series(0, 4) k`)
	if err != nil {
		t.Fatalf("scope ids: %v", err)
	}
	scope, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scope ids: %v", err)
	}
	tid := tenant.ID(tidText)

	from, to := time.Date(2026, 1, 20, 0, 0, 0, 0, time.UTC), time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC)
	later := pagination.Cursor{SortValue: time.Date(2026, 2, 15, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}
	const keyset = "ROW(created_at, id) < ROW("
	lists := []struct{ table, file, statement, state string }{
		{"orders", "sql/orders.sql", "ListOrdersPage", "confirmed"},
		{"quotations", "sql/quotations.sql", "ListQuotationsPage", "draft"},
	}
	for _, l := range lists {
		cases := []struct {
			name   string
			filter query.OrderListFilter
			cursor pagination.Cursor
			index  string // the index of orders.<table>, after idx_orders_<table>_
			sorts  bool
		}{
			{"the list as it opens", query.OrderListFilter{}, pagination.Cursor{}, "tenant_created", false},
			{"a later page", query.OrderListFilter{}, later, "tenant_created", false},
			{"one state", query.OrderListFilter{State: l.state}, pagination.Cursor{}, "tenant_state_created", false},
			{"one customer", query.OrderListFilter{CustomerLeadID: big}, pagination.Cursor{}, "tenant_lead_created", true},
			{"a placed range", query.OrderListFilter{PlacedFrom: &from, PlacedTo: &to}, pagination.Cursor{}, "tenant_created", false},
			{"a rep's scope", query.OrderListFilter{RestrictToLeads: true, LeadIDs: scope}, pagination.Cursor{}, "tenant_lead_created", true},
		}
		for _, c := range cases {
			t.Run(l.table+"/"+c.name, func(t *testing.T) { // arch-test:serial — shares one seeded tenant
				var params any
				var err error
				if l.table == "quotations" {
					params, err = adapters.QuotationPageParams(tid, quotationFilterOf(c.filter), c.cursor, 51)
				} else {
					params, err = adapters.ListPageParams(tid, c.filter, c.cursor, 51)
				}
				if err != nil {
					t.Fatalf("bind: %v", err)
				}
				plan := listPlan(t, tid, l.file, l.statement, params)
				requireIndexWalk(t, plan, "idx_orders_"+l.table+"_"+c.index, keyset, c.sorts)
			})
		}
	}
}

// quotationFilterOf is the quotation list's filter of the same shape as an order list's.
func quotationFilterOf(f query.OrderListFilter) query.QuotationListFilter {
	out := query.QuotationListFilter{
		CustomerLeadID: f.CustomerLeadID, PlacedFrom: f.PlacedFrom, PlacedTo: f.PlacedTo,
		RestrictToLeads: f.RestrictToLeads, LeadIDs: f.LeadIDs,
	}
	if f.State != "" {
		out.Statuses = []string{f.State}
	}
	return out
}

// listPlan is the plan a list reader runs: the shipped statement `name` of file, bound with the
// parameters the reader builds, planned in a transaction bound the way the reader binds it
// ([pg.SetTenantAndCustomPlansOnTx]: the tenant, and plan_cache_mode = force_custom_plan, so the
// statement is planned with its values, a custom plan).
func listPlan(t *testing.T, tenantID tenant.ID, file, name string, params any) string {
	t.Helper()
	tx, err := sharedPG.Pool().Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := pg.SetTenantAndCustomPlansOnTx(t.Context(), tx, tenantID.String()); err != nil {
		t.Fatalf("bind the tenant and custom plans: %v", err)
	}
	st := pgtest.ShippedStatement(t, file, name)
	plan, err := st.Plan(t.Context(), tx, st.Args(t, nil, namedParams(params))...)
	if rerr := tx.Rollback(context.WithoutCancel(t.Context())); rerr != nil {
		t.Fatalf("rollback: %v", rerr)
	}
	if err != nil {
		t.Fatalf("plan the shipped %s: %v", name, err)
	}
	return plan
}

// requireIndexWalk requires a plan to read exactly index and the indexes in also (nothing else), never by
// a sequential scan, with the keyset row comparison in index's Index Cond (a boundary of the walk, not a
// filter over rows already read), and no sort of any kind (Sort, Incremental Sort) unless sorts allows one.
func requireIndexWalk(t *testing.T, plan, index, keyset string, sorts bool, also ...string) {
	t.Helper()
	want := slices.Compact(slices.Sorted(slices.Values(append([]string{index}, also...))))
	if read := pgtest.IndexNames(plan); !slices.Equal(read, want) {
		t.Errorf("the plan reads %v, want exactly %v:\n%s", read, want, plan)
	}
	bounded := false
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		switch {
		case n.NodeType == "Seq Scan":
			t.Errorf("the plan scans %s:\n%s", n.Relation, plan)
		case strings.Contains(n.NodeType, "Sort") && !sorts:
			t.Errorf("the plan sorts (%s):\n%s", n.NodeType, plan)
		}
		if n.IndexName == index && strings.Contains(n.IndexCond, keyset) {
			bounded = true
		}
	})
	if keyset != "" && !bounded {
		t.Errorf("the keyset %q is not in the Index Cond of %s:\n%s", keyset, index, plan)
	}
}

// namedParams maps a sqlc parameter struct to its sqlc.arg names (TenantID → tenant_id).
func namedParams(params any) map[string]any {
	v := reflect.ValueOf(params)
	out := make(map[string]any, v.NumField())
	for i := range v.NumField() {
		var b strings.Builder
		name := v.Type().Field(i).Name
		for j, r := range name {
			if j > 0 && unicode.IsUpper(r) && unicode.IsLower(rune(name[j-1])) {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		}
		out[b.String()] = v.Field(i).Interface()
	}
	return out
}

// TestOrdersList_StockShortReadsItsPartialIndex pins the plan of the order list filtered to short orders: for the whole
// company, the partial index of the short ones, the keyset in its Index Cond and no Sort. Inside a scope of several
// customers the planner reads the customer index and sorts what it returns, as the unfiltered list does (see
// TestListPages_WalkTheirIndexes). Only the custom plan is pinned: the reader never plans the catch-all statement
// generic, and a generic plan cannot use a partial index behind a parameter.
func TestOrdersList_StockShortReadsItsPartialIndex(t *testing.T) {
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.orders", Where: "tenant_id IN (SELECT md5('sk' || g)::uuid FROM generate_series(0, 57) g)"})
	// 58 companies of 2,000 orders, one in four short (many pages of 51); a tenth of a company's orders are its large
	// customer's, the rest a hundred others'
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, created_at, created_by_membership_id,
			number_seq, seller_membership_id, company_state_code, place_of_supply, round_off_rule,
			stock_state, stock_requested_at, stock_requested_by_membership_id)
		 SELECT gen_random_uuid(), md5('sk' || (g % 58))::uuid, gen_random_uuid(),
		        CASE WHEN (g / 58) % 10 = 0 THEN md5('skbig' || (g % 58)) ELSE md5('skc' || (g % 5800)) END::uuid,
		        'confirmed', timestamptz '2026-01-01 00:00:00Z' + (g || ' minutes')::interval, gen_random_uuid(), g, gen_random_uuid(),
		        '29', '29', false,
		        CASE WHEN (g / 58) % 4 = 1 THEN 'short' ELSE 'held' END, now(), gen_random_uuid()
		 FROM generate_series(1, 116000) g`,
		`ANALYZE orders.orders`,
	} {
		if _, err := owner.Exec(t.Context(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	var tidText string
	if err := owner.QueryRow(t.Context(), `SELECT md5('sk1')::uuid::text`).Scan(&tidText); err != nil {
		t.Fatalf("company id: %v", err)
	}
	// a wide scope (every customer of the company): a narrow one reads the customer index, as the unfiltered list does
	rows, err := owner.Query(t.Context(), `SELECT md5('skc' || (1 + 58 * k))::uuid::text FROM generate_series(0, 99) k
		UNION ALL SELECT md5('skbig1')::uuid::text`)
	if err != nil {
		t.Fatalf("scope ids: %v", err)
	}
	scope, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scope ids: %v", err)
	}
	tid := tenant.ID(tidText)
	later := pagination.Cursor{SortValue: time.Date(2026, 2, 15, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}
	for _, c := range []struct {
		name   string
		filter query.OrderListFilter
		cursor pagination.Cursor
		index  string // after idx_orders_orders_
		sorts  bool
	}{
		{"the first page", query.OrderListFilter{StockShort: true}, pagination.Cursor{}, "tenant_stock_short", false},
		{"a later page", query.OrderListFilter{StockShort: true}, later, "tenant_stock_short", false},
		{"inside a scope", query.OrderListFilter{StockShort: true, RestrictToLeads: true, LeadIDs: scope}, pagination.Cursor{}, "tenant_lead_created", true},
	} {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — shares one seeded tenant
			params, err := adapters.ListPageParams(tid, c.filter, c.cursor, 51)
			if err != nil {
				t.Fatalf("bind: %v", err)
			}
			plan := listPlan(t, tid, "sql/orders.sql", "ListOrdersPage", params)
			requireIndexWalk(t, plan, "idx_orders_orders_"+c.index, "ROW(created_at, id) < ROW(", c.sorts)
		})
	}
}
