//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a few short statements.
// arch-test:sql-contract — the Home read of dispatch (home_facts.sql), run on real Postgres under RLS.
// arch-test:raw-sql-justified — the plan gate seeds a realistic company in bulk as the schema owner
//   (set-based SQL) and gathers its statistics as the owner does.
// arch-test:parallel-safe — the State tests mint FRESH tenant_ids on an RLS-scoped table and assert
//   no plan; the plan gate is serial (it changes the shared statistics) and so runs before them.

package adapters_test

import (
	"context"
	"strings"
	"sync/atomic"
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
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
)

// fakeOrdersOfLeads answers the orders of each lead from a fixed map (Orders' data, bound by
// the composition root in production) and counts the calls.
type fakeOrdersOfLeads struct {
	byLead map[string][]string
	calls  atomic.Int32
}

func (f *fakeOrdersOfLeads) OrderIDsOfLeads(_ context.Context, _ tenancy.ID, leadIDs []string) ([]string, error) {
	f.calls.Add(1)
	var out []string
	for _, l := range leadIDs {
		out = append(out, f.byLead[l]...)
	}
	return out, nil
}

// seedNote writes one consignment note straight into the table (status and dates are the
// point of the test, not the domain transitions) and returns its id.
func seedNote(t *testing.T, tenantID, orderID, status string, created time.Time, expected, dispatched *time.Time) string {
	t.Helper()
	conn, err := dispatchPool(t).Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), tenantID)
	id := uuid.NewString()
	_, err = conn.Exec(t.Context(), `
		INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, docket_number, box_count, weight_grams,
		                                        expected_delivery_at, dispatched_at, created_at, created_by_membership_id)
		VALUES ($1, $2, $3, $4, $5, 'Speedline Cargo', 'D-1', 3, 1000, $6, $7, $8, $9)`,
		id, tenantID, orderID, uuid.NewString(), status, expected, dispatched, created, uuid.NewString())
	require.NoError(t, err)
	return id
}

func TestHomeFacts_State_CountsWhatWaitsAndWhatIsOnTheRoad_AndListsTheFirstFew(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	orders := &fakeOrdersOfLeads{}
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool), orders)
	tid, other := uuid.NewString(), uuid.NewString()
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	day := func(d int) *time.Time { v := now.AddDate(0, 0, d); return &v }
	order := uuid.NewString

	oldWaiting := seedNote(t, tid, order(), "pending", ago(30), nil, nil)
	seedNote(t, tid, order(), "pending", ago(2), nil, nil)
	late := seedNote(t, tid, order(), "dispatched", ago(80), day(-2), new(ago(70)))
	seedNote(t, tid, order(), "in_transit", ago(60), day(1), new(ago(50)))
	seedNote(t, tid, order(), "in_transit", ago(55), nil, new(ago(40)))
	seedNote(t, tid, order(), "delivered", ago(200), day(-5), new(ago(190)))
	seedNote(t, tid, order(), "failed", ago(200), nil, nil)
	seedNote(t, other, order(), "pending", ago(100), nil, nil)

	got, err := facts.State(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{}, now, ago(24), 2, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, got.ToSend)
	require.EqualValues(t, 1, got.ToSendOver, "one waited longer than a day")
	require.EqualValues(t, 3, got.OnRoad, "delivered and failed are off the road")
	require.EqualValues(t, 1, got.Late, "only the dispatched note past its expected date")
	require.Len(t, got.Waiting, 1)
	require.Equal(t, oldWaiting, got.Waiting[0].ID, "the oldest waiting first")
	require.Len(t, got.Road, 2, "capped")
	require.Equal(t, late, got.Road[0].ID, "the late one leads")
	require.Equal(t, "Speedline Cargo", got.Road[0].Carrier)
	require.False(t, got.Road[0].ExpectedAt.IsZero())
	require.Zero(t, orders.calls.Load(), "the whole company needs no order lookup")
}

// Review RG1-C2: a restricted scope sees only the notes of its leads' orders, the binding of
// the dispatch list (C-3); a scope with no lead, or whose leads hold no order, sees none.
func TestHomeFacts_State_UnderARestrictedScope_ReadsOnlyTheNotesOfItsLeadsOrders(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	tid := tenancy.ID(uuid.NewString())
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	mineRoad, mineWaiting, theirRoad, theirWaiting := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	orders := &fakeOrdersOfLeads{byLead: map[string][]string{"lead-mine": {mineRoad, mineWaiting}, "lead-theirs": {theirRoad, theirWaiting}}}
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool), orders)
	road := seedNote(t, tid.String(), mineRoad, "in_transit", now.Add(-50*time.Hour), new(now.AddDate(0, 0, -1)), new(now.Add(-40*time.Hour)))
	waiting := seedNote(t, tid.String(), mineWaiting, "pending", now.Add(-2*time.Hour), nil, nil)
	seedNote(t, tid.String(), theirRoad, "in_transit", now.Add(-60*time.Hour), new(now.AddDate(0, 0, -2)), new(now.Add(-50*time.Hour)))
	seedNote(t, tid.String(), theirWaiting, "pending", now.Add(-30*time.Hour), nil, nil)

	got, err := facts.State(t.Context(), tid, homefacts.LeadRestriction{Restricted: true, LeadIDs: []string{"lead-mine"}}, now, now.AddDate(0, 0, -1), 8, 3)
	require.NoError(t, err)
	require.Equal(t, homefacts.DispatchState{ToSend: 1, OnRoad: 1, Late: 1}, homefacts.DispatchState{ToSend: got.ToSend, ToSendOver: got.ToSendOver, OnRoad: got.OnRoad, Late: got.Late},
		"only the caller's leads' notes are counted")
	require.Len(t, got.Road, 1)
	require.Equal(t, road, got.Road[0].ID)
	require.Len(t, got.Waiting, 1)
	require.Equal(t, waiting, got.Waiting[0].ID)

	all, err := facts.State(t.Context(), tid, homefacts.LeadRestriction{}, now, now.AddDate(0, 0, -1), 8, 3)
	require.NoError(t, err)
	require.EqualValues(t, 2, all.OnRoad, "the whole company sees both")

	calls := orders.calls.Load()
	none, err := facts.State(t.Context(), tid, homefacts.LeadRestriction{Restricted: true}, now, now.AddDate(0, 0, -1), 8, 3)
	require.NoError(t, err)
	require.Equal(t, homefacts.DispatchState{}, none, "a scope with no lead sees no note")
	require.Equal(t, calls, orders.calls.Load(), "and asks Orders nothing")
	none, err = facts.State(t.Context(), tid, homefacts.LeadRestriction{Restricted: true, LeadIDs: []string{"lead-without-orders"}}, now, now.AddDate(0, 0, -1), 8, 3)
	require.NoError(t, err)
	require.Equal(t, homefacts.DispatchState{}, none, "a scope whose leads hold no order sees no note")
}

// realisticNotes is the size of the company the plan gate reads: 5,000 consignment notes (about
// 1% still open, the rest delivered or failed), among twenty other companies of 300.
const realisticNotes = 5000

// seedRealisticNotes fills the notes of a company the way a real one looks, beside twenty others,
// as the schema owner, and gathers the planner statistics as the owner does (the application role
// does not own the table, and PostgreSQL then skips its ANALYZE with only a warning). The rows go
// away with the test, so they never change the statistics another test reads. It returns the
// orders of one rep's leads: 150 orders of the company, the delivered history included.
func seedRealisticNotes(t *testing.T, tid string) []string {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `
		INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, docket_number, box_count, weight_grams,
		                                        expected_delivery_at, dispatched_at, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), c.id, gen_random_uuid(), gen_random_uuid(),
		       CASE WHEN g % 100 = 0 THEN 'pending' WHEN g % 100 = 1 THEN 'in_transit' WHEN g % 100 = 2 THEN 'dispatched'
		            WHEN g % 100 = 3 THEN 'failed' ELSE 'delivered' END,
		       'Speedline Cargo', 'CN-' || g, 3, 1000,
		       timestamptz '2026-01-01' + g * interval '80 minutes' + interval '5 days',
		       timestamptz '2026-01-01' + g * interval '80 minutes' + interval '1 day',
		       timestamptz '2026-01-01' + g * interval '80 minutes', md5('dm')::uuid
		FROM (SELECT $1::uuid AS id, $2::int AS n UNION ALL SELECT md5('do' || k)::uuid, 300 FROM generate_series(1, 20) k) c
		CROSS JOIN LATERAL generate_series(1, c.n) g`, tid, realisticNotes)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = owner.Exec(context.WithoutCancel(ctx), `DELETE FROM dispatch.consignment_notes
			WHERE tenant_id = $1::uuid OR tenant_id IN (SELECT md5('do' || k)::uuid FROM generate_series(1, 20) k)`, tid)
	})
	_, err = owner.Exec(ctx, "ANALYZE dispatch.consignment_notes")
	require.NoError(t, err)
	rows, err := owner.Query(ctx, `SELECT order_id::text FROM dispatch.consignment_notes WHERE tenant_id = $1::uuid ORDER BY created_at LIMIT 150`, tid)
	require.NoError(t, err)
	orders, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return orders
}

// The Home statements as the application runs them, under RLS, planned custom and generic on a
// realistic company, for the whole company AND for a rep's scope (150 orders, RG1-C2), no
// `enable_*` switch set, a sequential scan failing. The whole company is served by
// idx_cn_tenant_status_created exactly (the open statuses). A scope has two bounded ways in, and
// the planner takes either from one set of statistics to the next (seen in this package): the
// open statuses with the order list as a filter (bounded by the company's open notes), or one
// probe per scope order of the (tenant, order) unique key (bounded by the scope's orders, at most
// one note each). The plan must be one of exactly those two. A Sort over the rows read is
// allowed: both bound them.
func TestHomeFacts_Statements_UseTheirOwnIndex(t *testing.T) {
	pool := dispatchPool(t)
	tid := uuid.NewString()
	scopeOrders := seedRealisticNotes(t, tid)
	conn, err := pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), tid)

	newest := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(realisticNotes * 80 * time.Minute)
	for scope, orders := range map[string][]string{"whole company": {}, "a rep's 150 orders": scopeOrders} {
		named := map[string]any{
			"tenant_id": tid, "now": newest, "send_cutoff": newest.AddDate(0, 0, -1), "row_limit": int32(8),
			"restrict_orders": len(orders) > 0, "order_ids": orders,
		}
		for _, name := range []string{"HomeDispatchCounts", "HomeRoadRows", "HomeWaitingRows"} {
			st := pgtest.ShippedStatement(t, "sql/home_facts.sql", name)
			for mode, plan := range map[string]func(pgx.Tx) (string, error){
				"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, st.Args(nil, named)...) },
				"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, st.Args(nil, named)...) },
			} {
				tx, err := conn.Begin(t.Context())
				require.NoError(t, err)
				got, err := plan(tx)
				require.NoError(t, tx.Rollback(t.Context()))
				require.NoError(t, err)
				byStatus := strings.Contains(got, `"Index Name": "idx_cn_tenant_status_created"`)
				byOrder := strings.Contains(got, `"Index Name": "consignment_notes_tenant_id_order_id_key"`)
				if len(orders) == 0 {
					require.True(t, byStatus, "%s, %s (%s) does not read the open statuses:\n%s", name, scope, mode, got)
				} else {
					require.True(t, byStatus || byOrder, "%s, %s (%s) reads neither the open statuses nor the scope's orders:\n%s", name, scope, mode, got)
				}
				require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s, %s (%s) seq-scans:\n%s", name, scope, mode, got)
			}
		}
	}
}
