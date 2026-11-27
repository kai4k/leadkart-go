//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a few short tenant-scoped txs.
// arch-test:sql-contract — the Home read of the caller's reminders (home_reminders.sql), on real Postgres under RLS.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

func (f reminderLockFixture) reminderAt(t *testing.T, ctx context.Context, lead crmlead.ID, assignee string, due time.Time) *reminder.Reminder {
	t.Helper()
	r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), f.tid, lead, assignee, assignee, due, "Offer the scheme", due.Add(-48*time.Hour))
	require.NoError(t, err)
	require.NoError(t, f.reminders.Add(ctx, r))
	return r
}

func TestHomeReminders_Agenda_IsTheCallersPendingReminders_DueByTheEndOfToday(t *testing.T) {
	f := newReminderLockFixture(t)
	pool := crmRepoFixture(t)
	facts := adapters.NewHomeFacts(pool, f.tx)
	ctx := withTenantCtx(t.Context(), uuid.MustParse(f.tid.String()))
	me, other := ids.NewV7().String(), ids.NewV7().String()
	now := time.Date(2026, 11, 24, 5, 12, 0, 0, time.UTC)
	dayEnd := time.Date(2026, 11, 24, 18, 30, 0, 0, time.UTC)

	lead := f.lead(t, ctx)
	late := f.reminderAt(t, ctx, lead, me, now.Add(-30*time.Hour))
	f.reminderAt(t, ctx, lead, me, now.Add(-2*time.Hour))
	next := f.reminderAt(t, ctx, lead, me, now.Add(time.Hour))
	f.reminderAt(t, ctx, lead, me, now.Add(3*time.Hour))
	f.reminderAt(t, ctx, lead, me, now.Add(30*time.Hour)) // tomorrow
	f.reminderAt(t, ctx, lead, other, now)                // someone else's

	got, err := facts.Agenda(t.Context(), tenancy.ID(f.tid.String()), me, now, dayEnd, now.Add(-24*time.Hour), 2)
	require.NoError(t, err)
	require.EqualValues(t, 4, got.DueToday)
	require.EqualValues(t, 1, got.OverdueOver24h)
	require.Len(t, got.Rows, 2)
	require.Equal(t, late.ID().String(), got.Rows[0].ID, "the earliest due first")
	require.Equal(t, lead.String(), got.Rows[0].LeadID)
	require.Equal(t, "Test Pharma Store", got.Rows[0].LeadName)
	require.Equal(t, "Pune", got.Rows[0].City)
	require.NotEmpty(t, got.Rows[0].Stage)
	require.NotEmpty(t, got.Rows[0].Temperature)
	require.NotNil(t, got.Next)
	require.Equal(t, next.ID().String(), got.Next.ID, "the next one from now to the end of today")
	require.Equal(t, "Offer the scheme", got.Next.Note)

	nobody, err := facts.Agenda(t.Context(), tenancy.ID(f.tid.String()), ids.NewV7().String(), now, dayEnd, now.Add(-24*time.Hour), 2)
	require.NoError(t, err)
	require.Zero(t, nobody.DueToday)
	require.Nil(t, nobody.Next)
}

func TestHomeReminders_Statements_NeverSeqScan(t *testing.T) {
	f := newReminderLockFixture(t)
	pool := crmRepoFixture(t)
	ctx := withTenantCtx(t.Context(), uuid.MustParse(f.tid.String()))
	me := ids.NewV7().String()
	lead := f.lead(t, ctx)
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i := range 150 {
		f.reminderAt(t, ctx, lead, me, base.Add(time.Duration(i)*time.Hour))
	}
	conn, err := pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), f.tid.String())
	for _, table := range []string{"crm.reminders", "crm.crm_leads"} {
		_, err = conn.Exec(t.Context(), "ANALYZE "+table)
		require.NoError(t, err)
	}
	_, err = conn.Exec(t.Context(), "SET enable_seqscan = off")
	require.NoError(t, err)

	named := map[string]any{
		"tenant_id": f.tid.String(), "assignee": me, "now": base, "day_end": base.AddDate(0, 0, 3), "cutoff": base, "row_limit": int32(3),
	}
	for _, name := range []string{"HomeReminderCounts", "HomeReminderRows", "HomeNextReminder"} {
		st := pgtest.ShippedStatement(t, "sql/home_reminders.sql", name)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, st.Args(nil, named)...) },
			"generic": func(tx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), tx, st.Args(nil, named)...) },
		} {
			tx, berr := conn.Begin(t.Context())
			require.NoError(t, berr)
			got, perr := plan(tx)
			require.NoError(t, tx.Rollback(t.Context()))
			require.NoError(t, perr)
			require.Contains(t, got, `"Index Name": "idx_crm_reminders_pending_assignee_due"`, "%s (%s):\n%s", name, mode, got)
			require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s (%s) seq-scans:\n%s", name, mode, got)
		}
	}
}
