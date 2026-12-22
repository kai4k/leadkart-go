//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a few short tenant-scoped txs.
// arch-test:sql-contract — the Home read of the caller's reminders (home_reminders.sql), on real Postgres under RLS.
// arch-test:raw-sql-reason — the plan gate seeds a realistic company in bulk as the schema owner
//   (set-based SQL) and gathers its statistics as the owner does.

package adapters_test

import (
	"context"
	"slices"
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

// seedRealisticReminders fills a company the way a real one looks: 2,000 customer leads and
// forty members with 400 reminders each (a quarter still pending, due from two months ago to a month ahead; the rest sent over the year), beside twenty
// other companies of 200 leads and 600 reminders, as the schema owner, and gathers the planner
// statistics as the owner does (the application role does not own the tables, and PostgreSQL then
// skips its ANALYZE with only a warning). The rows go away with the test. It returns one member
// (the caller).
func seedRealisticReminders(t *testing.T, tid string, now time.Time) string {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	companies := `(SELECT $1::uuid AS id, 2000 AS leads, 40 AS members UNION ALL SELECT md5('ho' || k)::uuid, 200, 2 FROM generate_series(1, 20) k)`
	for _, stmt := range []string{
		`SET session_replication_role = replica`, // no foreign keys: the rows are the statistics, not the graph
		`INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, city, created_at)
		 SELECT md5('hl' || c.id || g)::uuid, c.id, 'interested', 'warm', 'Store ' || g, '+9196' || lpad(g::text, 8, '0'), 'Pune', $2::timestamptz - interval '400 days'
		 FROM ` + companies + ` c CROSS JOIN LATERAL generate_series(1, c.leads) g`,
		`INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, created_by_membership_id, type, state, due_at, notes,
		                           sent_at, marked_sent_by_membership_id, created_at)
		 SELECT gen_random_uuid(), c.id, md5('hl' || c.id || (1 + (g * 7) % c.leads))::uuid, md5('hm' || c.id || m)::uuid, md5('hm' || c.id || m)::uuid,
		        'manual', CASE WHEN g % 4 = 0 THEN 'pending' ELSE 'sent' END,
		        CASE WHEN g % 4 = 0 THEN $2::timestamptz - interval '60 days' + (g / 4) * interval '21 hours 36 minutes'
		             ELSE $2::timestamptz - interval '330 days' + g * interval '19 hours' END, 'call',
		        CASE WHEN g % 4 <> 0 THEN $2::timestamptz - interval '1 day' END, CASE WHEN g % 4 <> 0 THEN md5('hm' || c.id || m)::uuid END,
		        $2::timestamptz - interval '400 days'
		 FROM ` + companies + ` c CROSS JOIN LATERAL generate_series(1, c.members) m CROSS JOIN LATERAL generate_series(1, 400) g`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = append(args, tid, now)
		}
		_, err = owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	seeded := `tenant_id = $1::uuid OR tenant_id IN (SELECT md5('ho' || k)::uuid FROM generate_series(1, 20) k)`
	// beside a long tail of 5,000 one-lead companies (md5('ho' || 21..5020)), each with one reminder
	tail := pgtest.Tail{Seed: "ho", From: 21, To: 5020, Each: 1, Like: tid}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.reminders", Where: seeded, Args: []any{tid}}, tail.Rows("crm.reminders"),
		pgtest.Rows{Table: "crm.crm_leads", Where: seeded, Args: []any{tid}}, tail.Rows("crm.crm_leads"))
	pgtest.SeedTail(t, owner, tail, "crm.crm_leads", "crm.reminders")
	for _, table := range []string{"crm.crm_leads", "crm.reminders"} {
		_, err = owner.Exec(ctx, "ANALYZE "+table)
		require.NoError(t, err)
	}
	var me string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('hm' || $1::uuid || 1)::uuid::text`, tid).Scan(&me))
	return me
}

// The Home statements as the application runs them, under RLS, planned custom (the mode the Home reader ships: JoinTxPgxTenantCustomPlans; a generic plan prices a
// bound company at the average one, where the company-wide follow-ups index ties the caller's) on a
// realistic company beside a long tail of one-lead companies (review RG1-I4; lane CR): each is served
// by its own index exactly, no `enable_*` switch is set, and a sequential scan fails. The caller's
// reminders walk the partial idx_crm_reminders_pending_assignee_due (their own open backlog) with the
// company fixed, in due order (no Sort), and every read of a row's lead is one probe of a unique key on
// its id: never a walk of the company's leads, which a generic plan took while the lead was joined on
// the company (the planner prices a company at 1 / n_distinct(tenant_id) of the table, about one lead
// beside the tail). The Home names its leads through the shared lead directory
// (`ListLeadContactsByIDs`, RG2-M8), gated in lead_directory_integration_test.go.
func TestHomeReminders_Statements_UseTheirOwnIndex(t *testing.T) {
	pool := crmRepoFixture(t)
	tid := uuid.NewString()
	now := time.Date(2026, 11, 24, 5, 12, 0, 0, time.UTC)
	me := seedRealisticReminders(t, tid, now)

	named := map[string]any{
		"tenant_id": tid, "assignee": me, "now": now, "day_end": now.Add(13 * time.Hour), "cutoff": now.AddDate(0, 0, -1),
		"row_limit": int32(3),
	}
	const reminders = "idx_crm_reminders_pending_assignee_due"
	leadKeys := pgtest.UniqueKeysWith(t, pool, "crm.crm_leads", "id")
	for _, g := range []struct {
		name      string
		leadProbe bool
	}{
		{"HomeReminderCounts", false},
		{"HomeReminderRows", true},
		{"HomeNextReminder", true},
	} {
		// arch-test:serial — the give-back vacuums the shared tables from a cleanup, so this test has to finish in Phase 1, not beside the package's parallel tests
		t.Run(g.name, func(t *testing.T) {
			st := pgtest.ShippedStatement(t, "sql/home_reminders.sql", g.name)
			for mode, plan := range map[string]func(pgx.Tx) (string, error){
				"custom": func(tx pgx.Tx) (string, error) { return st.Plan(t.Context(), tx, st.Args(t, nil, named)...) },
			} {
				tx, berr := pool.Begin(t.Context())
				require.NoError(t, berr)
				rlstest.SetSessionTenant(t, t.Context(), tx, tid)
				got, perr := plan(tx)
				require.NoError(t, tx.Rollback(t.Context()))
				require.NoError(t, perr)
				what := g.name + " (" + mode + ")"
				read := slices.DeleteFunc(pgtest.IndexNames(got), func(index string) bool {
					_, key := leadKeys.Indexes[index]
					return key
				})
				require.Equal(t, []string{reminders}, read, "%s reads other indexes than its own:\n%s", what, got)
				pgtest.ParsePlan(t, got).Walk(func(n pgtest.PlanNode) {
					if n.IndexName == reminders {
						require.Contains(t, n.IndexCond, "tenant_id = ", "%s reads %s without the company fixed:\n%s", what, reminders, got)
					}
				})
				if g.leadProbe {
					leadKeys.RequireProbes(t, got, what)
					require.NotContains(t, got, `"Node Type": "Sort"`, "%s sorts instead of walking its index in order:\n%s", what, got)
				}
				require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s seq-scans:\n%s", what, got)
			}
		})
	}
}
