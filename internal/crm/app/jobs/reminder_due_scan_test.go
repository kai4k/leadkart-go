package jobs_test

import (
	"context"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type dueScanner struct {
	candidates []jobs.DueCandidate
	cutoff     time.Time
}

func (s *dueScanner) DueReminders(_ context.Context, cutoff time.Time, _ int) ([]jobs.DueCandidate, error) {
	s.cutoff = cutoff
	return s.candidates, nil
}

func seedDueReminder(t *testing.T, repo *remindertest.FakeRepository, tid tenant.ID, due time.Time) reminder.ID {
	t.Helper()
	const lead, assignee, creator = "01923400-0000-7000-8000-aaaaaaaa0003", "01923400-0000-7000-8000-aaaaaaaa0004", "01923400-0000-7000-8000-aaaaaaaa0005"
	id := reminder.ID(ids.NewV7().String())
	r, err := reminder.NewManualReminder(id, tid, lead, assignee, creator, due, "call", due.Add(-48*time.Hour))
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), r))
	return id
}

func dueEvents(repo *remindertest.FakeRepository, id reminder.ID) int {
	n := 0
	for _, e := range repo.EmittedEventsByReminder[id] {
		if _, ok := e.(reminder.DueEvent); ok {
			n++
		}
	}
	return n
}

func TestReminderDueScan_NotifiesDueOnceAndSkipsDone(t *testing.T) {
	t.Parallel()
	const tid = tenant.ID("01923400-0000-7000-8000-aaaaaaaa0002")
	now := pinnedNow()
	repo := remindertest.NewFakeRepository()
	due := seedDueReminder(t, repo, tid, now.Add(5*time.Minute)) // inside the notice lead
	later := seedDueReminder(t, repo, tid, now.Add(2*time.Hour)) // a stale candidate: not due yet
	done := seedDueReminder(t, repo, tid, now.Add(-time.Hour))
	require.NoError(t, repo.UpdateByID(t.Context(), tid, done, func(r *reminder.Reminder) (bool, error) {
		return true, r.Cancel("01923400-0000-7000-8000-aaaaaaaa0005", "not needed", now)
	}))
	scan := &dueScanner{candidates: []jobs.DueCandidate{{TenantID: tid, ReminderID: due}, {TenantID: tid, ReminderID: later}, {TenantID: tid, ReminderID: done}}}
	w := jobs.NewReminderDueScanWorker(scan, repo, silentLog(), pinnedNow)

	require.NoError(t, w.Work(t.Context(), &river.Job[jobs.ReminderDueScanJob]{}))
	require.Equal(t, now.Add(reminder.DueNoticeLead), scan.cutoff, "the scan lists what is due within the notice lead")
	require.Equal(t, 1, dueEvents(repo, due))
	require.Zero(t, dueEvents(repo, later), "a reminder not due yet is not noticed")
	require.Zero(t, dueEvents(repo, done), "a cancelled reminder is not noticed")

	require.NoError(t, w.Work(t.Context(), &river.Job[jobs.ReminderDueScanJob]{}))
	require.Equal(t, 1, dueEvents(repo, due), "a second run raises nothing")
}
