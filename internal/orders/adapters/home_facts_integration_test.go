//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short txs.
// arch-test:sql-contract — the Home reads of orders (home_facts.sql), run on real Postgres under RLS.

package adapters_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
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
	q, err := facts.PackedWaitingForInvoice(t.Context(), tenancy.ID(tid), own, cutoff, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, q.Total)
	require.EqualValues(t, 1, q.OverCutoff, "one of the two packed orders of mine is older than the cut-off")
	require.Len(t, q.Oldest, 1)
	require.Equal(t, oldPacked, q.Oldest[0].ID, "the oldest waits first")
	require.EqualValues(t, 1, q.Oldest[0].Items)

	empty, err := facts.PackedWaitingForInvoice(t.Context(), tenancy.ID(tid), none, cutoff, 4)
	require.NoError(t, err)
	require.Zero(t, empty.Total)
	require.Empty(t, empty.Oldest)

	recent, err := facts.Recent(t.Context(), tenancy.ID(tid), own, 2)
	require.NoError(t, err)
	require.Len(t, recent, 2)
	require.True(t, recent[0].At.After(recent[1].At), "newest first")
	require.Equal(t, mine, recent[0].CustomerLeadID)
}

func TestHomeFacts_BusinessOffsetIsTheStoredPolicys_OrTheDefault(t *testing.T) {
	pool := ordersPool(t)
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool))
	got, err := facts.BusinessOffsetMinutes(t.Context(), tenancy.ID(uuid.NewString()))
	require.NoError(t, err)
	require.Equal(t, 330, got, "no stored policy: the default India offset")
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
	_, err = conn.Exec(t.Context(), "ANALYZE orders.orders")
	require.NoError(t, err)
	// At a few hundred rows the planner may price a scan below an index walk; production
	// tables are far larger. Turning the sequential scan off asks the real question: can an
	// index serve the statement at all.
	_, err = conn.Exec(t.Context(), "SET enable_seqscan = off")
	require.NoError(t, err)

	named := map[string]any{
		"tenant_id": tid.String(), "placed_from": base, "placed_to": base.AddDate(0, 3, 0), "cutoff": base,
		"restrict_leads": false, "lead_ids": []string{}, "row_limit": int32(4),
	}
	// Either tenant index serves the month count (the state-first one covers it as an
	// index-only scan); the queue needs the state-first one, the newest list the created one.
	for name, index := range map[string]string{
		"HomeOrderStateCounts": `"Index Name": "idx_orders_orders_tenant_`,
		"HomePackedWaiting":    `"Index Name": "idx_orders_orders_tenant_state_created"`,
		"HomeRecentOrders":     `"Index Name": "idx_orders_orders_tenant_created"`,
	} {
		st := pgtest.ShippedStatement(t, "sql/home_facts.sql", name)
		dbtx, err := conn.Begin(t.Context())
		require.NoError(t, err)
		plan, err := st.Plan(t.Context(), dbtx, st.Args(nil, named)...)
		require.NoError(t, dbtx.Rollback(t.Context()))
		require.NoError(t, err)
		require.Contains(t, plan, index, "%s does not use %s:\n%s", name, index, plan)
		require.False(t, strings.Contains(plan, `"Node Type": "Seq Scan"`), "%s seq-scans:\n%s", name, plan)
	}
}
