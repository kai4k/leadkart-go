//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short txs.
// arch-test:sql-contract — the Home reads of orders (home_facts.sql), run on real Postgres under RLS.
// arch-test:raw-sql-justified — the plan gate seeds ten thousand orders with their invoices, payments and
// receivables in four statements as the schema owner (the repositories insert one aggregate at a time, which
// cannot make a company of the size the planner needs) and deletes them again in t.Cleanup.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// seedPackedOrderAt persists an order that was confirmed and packed at the given instant.
func seedPackedOrderAt(t *testing.T, repo *adapters.OrderRepository, tid tenant.ID, lead string, at time.Time) string {
	t.Helper()
	o := seedOrderAt(t, repo, tid, lead, at)
	actor := membership.ID(uuid.NewString())
	require.NoError(t, repo.UpdateByID(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), tid, o.ID(), func(loaded *order.Order) (bool, error) {
		for _, step := range []func(membership.ID, time.Time) error{loaded.RecordTokenPayment, loaded.Confirm, loaded.MarkPacked} {
			if err := step(actor, at); err != nil {
				return false, err
			}
		}
		return true, nil
	}))
	return o.ID().String()
}

func TestHomeFacts_StateCountsQueuesAndRecent_FollowTheLeadRestrictionAndTheTenant(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderRepository(pool, tx)
	facts := adapters.NewHomeFacts(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	mine, theirs := uuid.NewString(), uuid.NewString()
	day := func(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, time.UTC) }

	seedOrderAt(t, repo, tid, mine, day(2, 9))
	seedOrderAt(t, repo, tid, theirs, day(3, 9))
	oldPacked := seedPackedOrderAt(t, repo, tid, mine, day(4, 9))
	seedPackedOrderAt(t, repo, tid, mine, day(20, 9))
	seedPackedOrderAt(t, repo, tid, theirs, day(5, 9))
	seedOrderAt(t, repo, tid, mine, day(1, 0).AddDate(0, -1, 0)) // last month: outside the window
	seedPackedOrderAt(t, repo, other, mine, day(4, 9))           // another company

	all := homefacts.LeadRestriction{}
	own := homefacts.LeadRestriction{Restricted: true, LeadIDs: []string{mine}}
	none := homefacts.LeadRestriction{Restricted: true}
	from, to := day(1, 0), day(1, 0).AddDate(0, 1, 0)

	counts := func(r homefacts.LeadRestriction) map[string]int64 {
		got, err := facts.StateCounts(t.Context(), tenancy.ID(tid), r, from, to)
		require.NoError(t, err)
		m := map[string]int64{}
		for _, c := range got {
			m[c.State] = c.Count
		}
		return m
	}
	require.Equal(t, map[string]int64{"quotation_approved": 2, "packed": 3}, counts(all))
	require.Equal(t, map[string]int64{"quotation_approved": 1, "packed": 2}, counts(own))
	require.Empty(t, counts(none), "a restricted scope with no leads reaches nothing")

	cutoff := day(10, 0)
	queues, err := facts.Queues(t.Context(), tenancy.ID(tid), own, cutoff, []string{"packed", "confirmed"}, 1)
	require.NoError(t, err)
	require.Len(t, queues, 1, "a state with no orders is absent")
	q := queues["packed"]
	require.EqualValues(t, 2, q.Total)
	require.EqualValues(t, 1, q.OverCutoff, "one of the two packed orders of mine is older than the cut-off")
	require.Len(t, q.Oldest, 1)
	require.Equal(t, oldPacked, q.Oldest[0].ID, "the oldest waits first")
	require.EqualValues(t, 1, q.Oldest[0].Items)
	require.Regexp(t, `^SO-\d{4,}$`, q.Oldest[0].Number, "the queue names the order by its human number")

	empty, err := facts.Queues(t.Context(), tenancy.ID(tid), none, cutoff, []string{"packed"}, 4)
	require.NoError(t, err)
	require.Empty(t, empty)

	recent, err := facts.Recent(t.Context(), tenancy.ID(tid), own, 2)
	require.NoError(t, err)
	require.Len(t, recent, 2)
	require.True(t, recent[0].At.After(recent[1].At), "newest first")
	require.Equal(t, mine, recent[0].CustomerLeadID)
	require.Regexp(t, `^SO-\d{4,}$`, recent[0].Number, "the recent list names the order by its human number")
}

func TestHomeFacts_PolicyIsTheStoredOne_OrTheDefault(t *testing.T) {
	pool := ordersPool(t)
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool))
	got, err := facts.Policy(t.Context(), tenancy.ID(uuid.NewString()))
	require.NoError(t, err)
	require.Equal(t, homefacts.BusinessPolicy{OffsetMinutes: 330, CreditTermsDays: 30}, got, "no stored policy: the defaults (India offset, 30-day terms)")
}

// realisticOrders is the size of the company the plan gate reads: 10,000 orders over nine months, 40
// minutes apart (the month the Home reads holds about 1,100), among twenty other companies of 300.
const realisticOrders = 10000

// seedRealisticOrders fills the orders, invoices, payments and receivables of a company the way a
// real one looks (about 6% of the orders open, most invoices paid), beside twenty others, as the
// schema owner, and gathers the planner statistics as the owner does (the application role does not
// own the tables, and PostgreSQL then skips an ANALYZE with only a warning). Planner choices at a
// few hundred rows are noise, so the plan gate seeds a company of the size it speaks about. The rows
// go away with the test, so they never change the statistics another test reads.
func seedRealisticOrders(t *testing.T, tid tenant.ID) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	for _, stmt := range []string{
		`SET session_replication_role = replica`, // no foreign keys: the rows are the statistics, not the graph
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise, grand_total_paise, number_seq,
		                            confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at, completed_at, cancelled_at, created_at, created_by_membership_id)
		 SELECT gen_random_uuid(), c.id, gen_random_uuid(), md5('gl' || (g % 1000))::uuid, s.state,
		        jsonb_build_array(jsonb_build_object('product_id', md5('gp' || (g % 300)), 'sku', 'S', 'description', 'd', 'quantity', 10, 'unit_mrp_paise', 1000, 'unit_sale_paise', 900, 'gst_rate_bps', 1200)),
		        (40000 + (g % 20) * 1000), 0, (40000 + (g % 20) * 1000), g,
		        CASE WHEN s.rank >= 3 THEN a.at + interval '1 hour' END, CASE WHEN s.rank >= 4 THEN a.at + interval '2 hours' END,
		        CASE WHEN s.rank >= 5 THEN a.at + interval '3 hours' END, CASE WHEN s.rank >= 6 THEN a.at + interval '1 day' END,
		        CASE WHEN s.rank >= 7 THEN a.at + interval '2 days' END, CASE WHEN s.rank >= 8 THEN a.at + interval '3 days' END,
		        CASE WHEN s.state = 'cancelled' THEN a.at + interval '1 hour' END, a.at, md5('gm')::uuid
		 FROM (SELECT $1::uuid AS id, $2::int AS n UNION ALL SELECT md5('go' || k)::uuid, 300 FROM generate_series(1, 20) k) c
		 CROSS JOIN LATERAL generate_series(1, c.n) g
		 CROSS JOIN LATERAL (SELECT timestamptz '2026-01-01' + g * interval '40 minutes' AS at) a
		 CROSS JOIN LATERAL (SELECT CASE
		        WHEN g % 100 < 82 THEN 'complete'  WHEN g % 100 < 88 THEN 'cancelled' WHEN g % 100 < 91 THEN 'quotation_approved'
		        WHEN g % 100 < 93 THEN 'token_paid' WHEN g % 100 < 95 THEN 'confirmed' WHEN g % 100 < 97 THEN 'packed'
		        WHEN g % 100 < 98 THEN 'invoiced' ELSE 'dispatched' END AS state) st
		 CROSS JOIN LATERAL (SELECT st.state, CASE st.state WHEN 'quotation_approved' THEN 1 WHEN 'token_paid' THEN 2 WHEN 'confirmed' THEN 3
		        WHEN 'packed' THEN 4 WHEN 'invoiced' THEN 5 WHEN 'dispatched' THEN 6 WHEN 'complete' THEN 8 ELSE 0 END AS rank) s`,
		`INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq, number_display, subtotal_paise, tax_paise, grand_total_paise, issued_at, issued_by_membership_id)
		 SELECT gen_random_uuid(), o.tenant_id, o.id, 'invoice', '2025-26', o.number_seq, 'INV/' || o.number_seq, o.grand_total_paise, 0, o.grand_total_paise, o.invoiced_at, md5('gm')::uuid
		 FROM orders.orders o WHERE (o.tenant_id = $1::uuid OR o.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k))
		   AND o.state IN ('complete', 'invoiced', 'dispatched')`,
		`INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id)
		 SELECT gen_random_uuid(), o.tenant_id, o.id, 'full', 'upi', o.grand_total_paise, o.completed_at, o.completed_at, md5('gm')::uuid
		 FROM orders.orders o WHERE (o.tenant_id = $1::uuid OR o.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k))
		   AND o.state = 'complete' AND o.number_seq % 7 <> 0`,
		`INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise, credited_paise, outstanding_paise, created_by_membership_id)
		 SELECT i.tenant_id, i.id, i.order_id, o.customer_lead_id, i.number_display, i.issued_at, i.grand_total_paise,
		        COALESCE(p.amount_paise, 0), 0, i.grand_total_paise - COALESCE(p.amount_paise, 0), md5('gm')::uuid
		 FROM orders.invoices i JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
		 LEFT JOIN orders.payments p ON p.tenant_id = i.tenant_id AND p.order_id = i.order_id
		 WHERE i.tenant_id = $1::uuid OR i.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k)`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = append(args, tid.String())
		}
		if strings.Contains(stmt, "$2") {
			args = append(args, realisticOrders)
		}
		_, err = owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	t.Cleanup(func() {
		done := context.WithoutCancel(ctx)
		_, _ = owner.Exec(done, `SET session_replication_role = replica`)
		for _, table := range []string{"orders.receivables", "orders.payments", "orders.invoices", "orders.orders"} {
			_, _ = owner.Exec(done, `DELETE FROM `+table+` WHERE tenant_id = $1::uuid OR tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k)`, tid.String())
		}
	})
	for _, table := range []string{"orders.orders", "orders.payments", "orders.invoices", "orders.receivables"} {
		_, err = owner.Exec(ctx, "ANALYZE "+table)
		require.NoError(t, err)
	}
}

// The Home statements as the application runs them, under RLS: the month count and the
// invoice queue are served by the tenant/state/created indexes, never a sequential scan.
func TestHomeFacts_Statements_NeverSeqScan(t *testing.T) {
	pool := ordersPool(t)
	tid := tenant.ID(uuid.NewString())
	seedRealisticOrders(t, tid)
	conn, err := pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), tid.String())

	// The orders run from 2026-01-01 at 40 minutes apart; the Home reads "this month" (September),
	// the last week, the thirty days of credit terms and the invoice ageing from the newest of them.
	newest := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(realisticOrders * 40 * time.Minute)
	monthFrom := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	named := map[string]any{
		"tenant_id": tid.String(), "placed_from": monthFrom, "placed_to": monthFrom.AddDate(0, 1, 0), "cutoff": newest.AddDate(0, 0, -1),
		"restrict_leads": false, "lead_ids": []string{}, "row_limit": int32(4),
		"states": []string{"confirmed", "packed", "invoiced"}, "per_state": int32(4),
		"due_cutoff": newest.AddDate(0, 0, -30), "cut_16": newest.AddDate(0, 0, -16), "cut_31": newest.AddDate(0, 0, -31), "cut_61": newest.AddDate(0, 0, -61),
		"received_from": newest.AddDate(0, 0, -7), "received_to": newest, "offset_minutes": int32(330),
	}
	// Each statement must be served by its own index, exactly: the month reads by the tenant/created
	// range, the queues by the tenant/state/created one, the newest lists by the ordered walk of their
	// index (no Sort node: the first rows are the answer), the money reads by the receivables and
	// payments indexes added for them. The company is large enough that the planner has no tie to
	// break: g5b's unique (tenant, number) index, the narrowest index of orders.orders, is never
	// chosen here, so it needs no exception. No `enable_*` switch is set; a sequential scan fails.
	noSort := map[string]bool{"HomeRecentOrders": true, "HomeOverdueReceivables": true, "HomeRecentPayments": true}
	for name, indexes := range map[string][]string{
		"HomeOrderStateCounts":      {"idx_orders_orders_tenant_created"},
		"HomeQueues":                {"idx_orders_orders_tenant_state_created"},
		"HomeRecentPaymentsOfLeads": {"idx_orders_orders_tenant_lead_created", "idx_orders_payments_tenant_order_received"},
		"HomeRecentOrders":          {"idx_orders_orders_tenant_created"},
		"HomeTopProducts":           {"idx_orders_orders_tenant_created"},
		"HomeSalesBySeller":         {"idx_orders_orders_tenant_created"},
		"HomeReceivablesTotals":     {"idx_orders_receivables_tenant_open_issued"},
		"HomeOverdueReceivables":    {"idx_orders_receivables_tenant_open_issued"},
		"HomeCollectedByDay":        {"idx_orders_payments_tenant_received"},
		"HomeRecentPayments":        {"idx_orders_payments_tenant_received"},
	} {
		st := pgtest.ShippedStatement(t, "sql/home_facts.sql", name)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(t.Context(), dbtx, st.Args(nil, named)...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), dbtx, st.Args(nil, named)...) },
		} {
			dbtx, err := conn.Begin(t.Context())
			require.NoError(t, err)
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(t.Context()))
			require.NoError(t, err)
			for _, index := range indexes {
				require.Contains(t, got, `"Index Name": "`+index+`"`, "%s (%s) does not use %s:\n%s", name, mode, index, got)
			}
			if noSort[name] {
				require.NotContains(t, got, `"Node Type": "Sort"`, "%s (%s) sorts instead of walking its index in order:\n%s", name, mode, got)
			}
			require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s (%s) seq-scans:\n%s", name, mode, got)
		}
	}
}
