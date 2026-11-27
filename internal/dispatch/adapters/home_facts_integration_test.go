//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a few short statements.
// arch-test:sql-contract — the Home read of dispatch (home_facts.sql), run on real Postgres under RLS.
// arch-test:parallel-safe — every test mints a FRESH tenant_id and the table is RLS-scoped.

package adapters_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
)

// seedNote writes one consignment note straight into the table (status and dates are the
// point of the test, not the domain transitions).
func seedNote(t *testing.T, tenantID, status string, created time.Time, expected, dispatched *time.Time) string {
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
		id, tenantID, uuid.NewString(), uuid.NewString(), status, expected, dispatched, created, uuid.NewString())
	require.NoError(t, err)
	return id
}

func TestHomeFacts_State_CountsWhatWaitsAndWhatIsOnTheRoad_AndListsTheFirstFew(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool))
	tid, other := uuid.NewString(), uuid.NewString()
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	day := func(d int) *time.Time { v := now.AddDate(0, 0, d); return &v }

	oldWaiting := seedNote(t, tid, "pending", ago(30), nil, nil)
	seedNote(t, tid, "pending", ago(2), nil, nil)
	late := seedNote(t, tid, "dispatched", ago(80), day(-2), new(ago(70)))
	seedNote(t, tid, "in_transit", ago(60), day(1), new(ago(50)))
	seedNote(t, tid, "in_transit", ago(55), nil, new(ago(40)))
	seedNote(t, tid, "delivered", ago(200), day(-5), new(ago(190)))
	seedNote(t, tid, "failed", ago(200), nil, nil)
	seedNote(t, other, "pending", ago(100), nil, nil)

	got, err := facts.State(t.Context(), tenancy.ID(tid), now, ago(24), 2, 1)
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
}

// The statements as the application runs them, under RLS, planned custom and generic.
func TestHomeFacts_Statements_NeverSeqScan(t *testing.T) {
	pool := dispatchPool(t)
	tid := uuid.NewString()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 120 {
		status := []string{"pending", "dispatched", "delivered"}[i%3]
		seedNote(t, tid, status, base.Add(time.Duration(i)*time.Hour), new(base.AddDate(0, 0, 5)), new(base))
	}
	conn, err := pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), tid)
	_, err = conn.Exec(t.Context(), "ANALYZE dispatch.consignment_notes")
	require.NoError(t, err)
	_, err = conn.Exec(t.Context(), "SET enable_seqscan = off")
	require.NoError(t, err)

	named := map[string]any{"tenant_id": tid, "now": base, "send_cutoff": base, "row_limit": int32(4)}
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
			require.Contains(t, got, `"Index Name": "idx_cn_tenant_`, "%s (%s):\n%s", name, mode, got)
			require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s (%s) seq-scans:\n%s", name, mode, got)
		}
	}
}
