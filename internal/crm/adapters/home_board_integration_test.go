//go:build integration

// arch-test:no-timeout-needed — per-test clone database; seeding is a few short tenant-scoped txs.
// arch-test:sql-contract — the Home's manager widgets (home_pipeline.sql), on real Postgres under RLS.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
)

func TestHomeBoard_CountsStayInsideTheCallersScope(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	facts := adapters.NewHomeFacts(crmRepoFixture(t), f.tx)
	ctx := withTenantCtx(t.Context(), uuid.MustParse(f.tid.String()))
	me, other := ids.NewV7().String(), ids.NewV7().String()
	now := f.now.Add(48 * time.Hour)
	tid := tenancy.ID(f.tid.String())

	lead := f.lead(t, ctx) // new, unassigned: in the pool
	f.reminderAt(t, ctx, lead, me, now.Add(-time.Hour))
	f.reminderAt(t, ctx, lead, other, now.Add(-time.Hour))

	all := homefacts.OwnerScope{}
	mineAndPool := homefacts.OwnerScope{Restricted: true, Members: []string{me}, Pool: true}
	mineOnly := homefacts.OwnerScope{Restricted: true, Members: []string{me}}

	for name, c := range map[string]struct {
		scope         homefacts.OwnerScope
		overdue, open int64
	}{
		"company":       {all, 2, 1},
		"mine and pool": {mineAndPool, 2, 1},
		"mine only":     {mineOnly, 0, 0}, // the lead is unassigned: outside the scope
	} {
		overdue, err := facts.TeamOverdue(t.Context(), tid, c.scope, now, 5)
		require.NoError(t, err, name)
		require.EqualValues(t, c.overdue, overdue.Total, name)
		p, err := facts.Pipeline(t.Context(), tid, c.scope, f.now.Add(-time.Hour), now)
		require.NoError(t, err, name)
		var open int64
		for _, s := range p.Open {
			open += int64(s.Count)
		}
		require.Equal(t, c.open, open, name)
		require.Zero(t, p.Converted+p.Lost, name)
		load, err := facts.LeadLoad(t.Context(), tid, c.scope, 5)
		require.NoError(t, err, name)
		require.Zero(t, load.Total, name)
		_, err = facts.HotNotCalled(t.Context(), tid, c.scope, now, 5)
		require.NoError(t, err, name)
	}
	pool, err := facts.LeadPool(t.Context(), tid, f.now.Add(-time.Hour))
	require.NoError(t, err)
	require.EqualValues(t, 1, pool.Count)
}

// Each statement runs under RLS on the realistic company of home_reminders_integration_test.go and
// must reach its rows through an index.
func TestHomeBoard_Statements_UseAnIndex(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	tid := uuid.NewString()
	now := time.Date(2026, 11, 24, 5, 12, 0, 0, time.UTC)
	me := seedRealisticReminders(t, tid, now)
	named := map[string]any{
		"tenant_id": tid, "now": now, "day_start": now.Add(-5 * time.Hour), "before": now.AddDate(0, 0, -1),
		"from_at": now.AddDate(0, -1, 0), "until": now, "owner_restricted": true, "owner_members": []string{me},
		"owner_pool": false, "row_limit": int32(5),
	}
	for _, name := range []string{"HomeTeamOverdue", "HomeLeadPool", "HomeHotNotCalled", "HomeLeadLoad", "HomePipelineOpen", "HomePipelineClosed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := pgtest.ShippedStatement(t, "sql/home_pipeline.sql", name)
			tx, err := pool.Begin(t.Context())
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, t.Context(), tx, tenancy.ID(tid))
			got, err := st.Plan(t.Context(), tx, st.Args(t, nil, named)...)
			require.NoError(t, tx.Rollback(t.Context()))
			require.NoError(t, err)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s seq-scans:\n%s", name, got)
		})
	}
}
