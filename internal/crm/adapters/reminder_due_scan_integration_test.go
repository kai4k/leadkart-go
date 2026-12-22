//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — reads one reminder's stored notice marker back, and seeds 60,000 reminders as the schema
// owner for the all-companies scan's plan gate.

package adapters_test

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/riverqueue/river"
)

type fixedCandidates []jobs.DueCandidate

func (c fixedCandidates) DueReminders(context.Context, time.Time, int) ([]jobs.DueCandidate, error) {
	return c, nil
}

// Two runners over the same candidates raise one notice per reminder: the second finds it marked under the row lock.
// The notice is the outbox's crm.reminder_due.v1; a reminder not yet inside its lead window and one the real scan
// lists as a candidate are told apart by the real scanner.
func TestReminderDueScan_TwoRunnersNotifyOnce(t *testing.T) {
	t.Parallel()
	f := newReminderLockFixture(t)
	ctx := withTenantCtxFromString(t.Context(), f.tid.String())
	lead := f.lead(t, ctx)
	assignee := ids.NewV7().String()
	// the test's own clock, years before any other test's reminders: the scan lists every company's reminders in due order under one limit, so a
	// earlier-due rows of other tenants must not be able to fill it before these are read
	now := time.Date(2001, 5, 6, 7, 8, 9, 0, time.UTC)
	mk := func(due time.Time) reminder.ID {
		r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), f.tid, lead, assignee, assignee, due, "call", due.Add(-time.Hour))
		require.NoError(t, err)
		require.NoError(t, f.reminders.Add(ctx, r))
		return r.ID()
	}
	soon, later := mk(now.Add(2*time.Minute)), mk(now.Add(3*time.Hour))
	pool := crmRepoFixture(t)

	listed, err := adapters.NewReminderDueScannerPG(pool, f.tx).DueReminders(t.Context(), now.Add(reminder.DueNoticeLead), jobs.ReminderDueScanLimit)
	require.NoError(t, err)
	var ours []jobs.DueCandidate
	for _, c := range listed {
		if c.TenantID == f.tid {
			ours = append(ours, c)
		}
	}
	require.Equal(t, []jobs.DueCandidate{{TenantID: f.tid, ReminderID: soon}}, ours, "the scan lists the reminder inside its lead window, not the later one")

	// both runners are given both reminders, the later one too (a stale candidate): it is not noticed either
	both := fixedCandidates{{TenantID: f.tid, ReminderID: soon}, {TenantID: f.tid, ReminderID: later}}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			w := jobs.NewReminderDueScanWorker(both, f.reminders, slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return now })
			require.NoError(t, w.Work(t.Context(), &river.Job[jobs.ReminderDueScanJob]{}))
		})
	}
	wg.Wait()

	noticed := map[string]int{}
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderTenantID) == f.tid.String() && row.Message.Metadata.Get(messaging.HeaderEventType) == "crm.reminder_due.v1" {
			noticed[string(row.Message.Payload)]++
		}
	}
	require.Len(t, noticed, 1, "one reminder is noticed: %v", noticed)
	for payload, n := range noticed {
		require.Equal(t, 1, n, "the notice is raised once, not once per runner: %s", payload)
		require.Contains(t, payload, soon.String())
	}
	got, err := f.reminders.GetByID(t.Context(), f.tid, soon)
	require.NoError(t, err)
	require.False(t, got.DueNotifiedAt().IsZero())
	still, err := f.reminders.GetByID(t.Context(), f.tid, later)
	require.NoError(t, err)
	require.True(t, still.DueNotifiedAt().IsZero())
}

// platformBeginner opens each plan's transaction with platform scope, the scope the all-companies scan runs in.
type platformBeginner struct {
	t  testing.TB
	db pgtest.Beginner
}

func (p platformBeginner) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.db.Begin(ctx)
	if err == nil {
		rlstest.SetSessionPlatformLocal(p.t, ctx, tx)
	}
	return tx, err
}

// The all-companies due scan reads its own partial index in due order, with no Sort and no Seq Scan, whatever the
// plan mode (the scan is a platform read: custom and generic).
func TestReminderDueScan_StatementReadsItsOwnIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	seedReminderCompanies(t, "d", `INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, due_notified_at)
		SELECT gen_random_uuid(), md5($1::text ||'t' || (g % 6))::uuid, md5($1::text ||'l' || (g % 3000))::uuid, md5($1::text ||'a' || (g % 400))::uuid,
		       'manual', 'pending', now() + ((g - 30000) || ' minutes')::interval, now(), CASE WHEN g % 5 = 0 THEN now() END
		FROM generate_series(1, 60000) g`)
	// a tenth of the leads are lost: the scan skips their reminders
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	_, err = owner.Exec(ctx, `UPDATE crm.crm_leads SET stage = 'lost', lost_reason = 'x', lost_at = now() WHERE tenant_id IN (SELECT md5('dt' || g)::uuid FROM generate_series(0, 5) g) AND abs(hashtext(id::text)) % 10 = 0`)
	pgtest.Analyze(t, owner, "crm.crm_leads") // after the update: the gate's statistics are the ones its own seed left
	var tenantID string
	require.NoError(t, sharedPG.Pool(t).QueryRow(ctx, `SELECT md5('dt0')::text::uuid::text`).Scan(&tenantID))
	pgtest.SortGate(t, platformBeginner{t: t, db: sharedPG.Pool(t)}, []pgtest.SortGateRow{{
		Name:      "due candidates",
		Statement: pgtest.ShippedStatement(t, "sql/reminders.sql", "ListRemindersDueToNotifyAllTenants"),
		Named:     map[string]any{"cutoff": time.Now().Add(reminder.DueNoticeLead), "row_limit": int32(jobs.ReminderDueScanLimit)},
		Tenant:    tenantID, Modes: []pgtest.PlanMode{pgtest.Custom, pgtest.Generic},
		WantIndexes: []string{"idx_crm_leads_lost", "idx_crm_reminders_due_unnotified"}, WantSorts: 0,
	}})
}
