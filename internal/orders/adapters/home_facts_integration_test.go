//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short txs.
// arch-test:sql-contract — the Home reads of orders (home_facts.sql), run on real Postgres under RLS.

package adapters_test

import (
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

// The Home statements as the application runs them, under RLS: the month count and the
// invoice queue are served by the tenant/state/created indexes, never a sequential scan.
func TestHomeFacts_Statements_NeverSeqScan(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderRepository(pool, tx)
	tid := tenant.ID(uuid.NewString())
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 300 {
		seedOrderAt(t, repo, tid, uuid.NewString(), base.Add(time.Duration(i)*time.Hour))
		seedOrderAt(t, repo, tenant.ID(uuid.NewString()), uuid.NewString(), base.Add(time.Duration(i)*time.Hour))
	}
	conn, err := pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), tid.String())
	// Payments and open receivables behind the orders, so the planner sees rows to choose among.
	_, err = conn.Exec(t.Context(), `
		INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id)
		SELECT gen_random_uuid(), tenant_id, id, 'full', 'upi', 1000, created_at, created_at, created_by_membership_id
		FROM orders.orders WHERE tenant_id = $1`, tid.String())
	require.NoError(t, err)
	_, err = conn.Exec(t.Context(), `
		INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq, number_display,
		                             subtotal_paise, tax_paise, grand_total_paise, issued_at, issued_by_membership_id)
		SELECT gen_random_uuid(), tenant_id, id, 'invoice', '2025-26', row_number() OVER (ORDER BY created_at), 'INV-' || id,
		       grand_total_paise, 0, grand_total_paise, created_at, created_by_membership_id
		FROM orders.orders WHERE tenant_id = $1`, tid.String())
	require.NoError(t, err)
	_, err = conn.Exec(t.Context(), `
		INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
		                                billed_paise, received_paise, credited_paise, outstanding_paise, created_by_membership_id)
		SELECT i.tenant_id, i.id, i.order_id, o.customer_lead_id, i.number_display, i.issued_at, 5000, 0, 0, 5000, i.issued_by_membership_id
		FROM orders.invoices i JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
		WHERE i.tenant_id = $1`, tid.String())
	require.NoError(t, err)
	for _, table := range []string{"orders.orders", "orders.payments", "orders.invoices", "orders.receivables"} {
		_, err = conn.Exec(t.Context(), "ANALYZE "+table)
		require.NoError(t, err)
	}
	// At a few hundred rows the planner may price a scan below an index walk; production
	// tables are far larger. Turning the sequential scan off asks the real question: can an
	// index serve the statement at all.
	_, err = conn.Exec(t.Context(), "SET enable_seqscan = off")
	require.NoError(t, err)
	// The plans run on an owner connection (see beginPlanTx), which needs the same switch.
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	defer func() { require.NoError(t, owner.Close(t.Context())) }()
	_, err = owner.Exec(t.Context(), "SET enable_seqscan = off")
	require.NoError(t, err)

	now := base.AddDate(0, 3, 0)
	named := map[string]any{
		"tenant_id": tid.String(), "placed_from": base, "placed_to": now, "cutoff": base,
		"restrict_leads": false, "lead_ids": []string{}, "row_limit": int32(4),
		"states": []string{"confirmed", "packed", "invoiced"}, "per_state": int32(4),
		"due_cutoff": now, "cut_16": now, "cut_31": now, "cut_61": now,
		"received_from": base, "received_to": now, "offset_minutes": int32(330),
	}
	// Either tenant index serves the month reads (the state-first one covers the count as an
	// index-only scan); the queues need the state-first one, the newest list the created one;
	// the money reads walk the receivables and payments indexes added for them.
	for name, index := range map[string]string{
		"HomeOrderStateCounts":      `"Index Name": "idx_orders_orders_tenant_`,
		"HomeQueues":                `"Index Name": "idx_orders_orders_tenant_`,
		"HomeRecentPaymentsOfLeads": `"Index Name": "idx_orders_`,
		"HomeRecentOrders":          `"Index Name": "idx_orders_orders_tenant_created"`,
		"HomeTopProducts":           `"Index Name": "idx_orders_orders_tenant_`,
		"HomeSalesBySeller":         `"Index Name": "idx_orders_orders_tenant_`,
		"HomeReceivablesTotals":     `"Index Name": "idx_orders_receivables_tenant_open_issued"`,
		"HomeOverdueReceivables":    `"Index Name": "idx_orders_receivables_tenant_open_issued"`,
		"HomeCollectedByDay":        `"Index Name": "idx_orders_payments_tenant_received"`,
		"HomeRecentPayments":        `"Index Name": "idx_orders_payments_tenant_received"`,
	} {
		st := pgtest.ShippedStatement(t, "sql/home_facts.sql", name)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(t.Context(), dbtx, st.Args(nil, named)...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), dbtx, st.Args(nil, named)...) },
		} {
			dbtx := beginPlanTx(t, owner, tid.String())
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(t.Context()))
			require.NoError(t, err)
			require.Contains(t, got, index, "%s (%s) does not use %s:\n%s", name, mode, index, got)
			require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s (%s) seq-scans:\n%s", name, mode, got)
		}
	}
}

// beginPlanTx opens a transaction that plans as the application role inside one company, without
// the unique (tenant, number) index. At a few hundred rows the planner prices that narrow
// tenant-prefixed index (its only job is to refuse a repeated number) as well as the indexes the
// Home statements are written for, and picks it by size alone; on a production table it never
// serves a month range, a state queue or a newest-first list. DDL is transactional, so the drop is
// undone by the caller's rollback and no other test sees it.
func beginPlanTx(t *testing.T, owner *pgx.Conn, tenantID string) pgx.Tx {
	t.Helper()
	tx, err := owner.Begin(t.Context())
	require.NoError(t, err)
	for _, stmt := range []string{
		"DROP INDEX orders.uq_orders_orders_tenant_number",
		"SET LOCAL ROLE leadkart_app",
	} {
		_, err = tx.Exec(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}
	rlstest.SetSessionTenant(t, t.Context(), tx, tenantID)
	return tx
}
