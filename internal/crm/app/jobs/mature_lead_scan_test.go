package jobs_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
)

// pinnedNow gives the worker a deterministic clock so the cutoff +
// due_at + emitted-event timestamps are stable across runs.
func pinnedNow() time.Time { return time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC) }

func silentLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// stubScanner is the test-side [jobs.LeadScanner]. Returns whatever
// the test seeds via SetCandidates; returns an error when SetErr is
// non-nil.
type stubScanner struct {
	candidates []jobs.MatureLeadCandidate
	err        error
}

func (s *stubScanner) MatureLeads(_ context.Context, _ time.Time, after jobs.MatureLeadCandidate, limit int) ([]jobs.MatureLeadCandidate, error) {
	if s.err != nil {
		return nil, s.err
	}
	from := slices.IndexFunc(s.candidates, func(c jobs.MatureLeadCandidate) bool { return c.LeadID == after.LeadID }) + 1
	return s.candidates[from:min(from+limit, len(s.candidates))], nil
}

// stubOrders is the test-side [jobs.LastOrderReader]: the last order date of each lead that has one.
type stubOrders struct {
	last map[string]time.Time
	err  error
}

func (s stubOrders) LastOrderDates(_ context.Context, _ tenancy.ID, _ []string) (map[string]time.Time, error) {
	return s.last, s.err
}

// seedConvertedLead inserts a CrmLead in the supplied tenant + drives
// it through StageContacted → ... → StageConverted so the
// CreateReminderHandler's lead-existence probe succeeds.
func seedConvertedLead(t *testing.T, leads *crmleadtest.FakeRepository, tid tenancy.ID, assignee string) crmlead.ID {
	t.Helper()
	l, err := crmlead.New(
		crmlead.ID(ids.NewV7().String()),
		tid,
		crmlead.Profile{ContactName: "Mature", PhoneE164: "+919812345678"},
		"01923400-0000-7000-8000-cccccccc0001",
		pinnedNow(),
	)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := l.Assign(assignee, "01923400-0000-7000-8000-cccccccc0002", "first", pinnedNow()); err != nil {
		t.Fatalf("seed assign: %v", err)
	}
	if err := leads.Add(t.Context(), l); err != nil {
		t.Fatalf("seed Add: %v", err)
	}
	return l.ID()
}

func TestMatureLeadScanWorker_CreatesReminders(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	reminders := remindertest.NewFakeRepository()
	tid := tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	assignee := "01923400-0000-7000-8000-aaaaaaaa0010"
	leadA := seedConvertedLead(t, leads, tid, assignee)
	leadB := seedConvertedLead(t, leads, tid, assignee)

	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
		func() reminder.ID { return reminder.ID(ids.NewV7().String()) })

	scanner := &stubScanner{candidates: []jobs.MatureLeadCandidate{
		{TenantID: tid, LeadID: leadA, AssignedToMembershipID: assignee, ConvertedAt: pinnedNow().Add(-100 * 24 * time.Hour), MatureAfterDays: 90},
		{TenantID: tid, LeadID: leadB, AssignedToMembershipID: assignee, ConvertedAt: pinnedNow().Add(-100 * 24 * time.Hour), MatureAfterDays: 90},
	}}
	w := jobs.NewMatureLeadScanWorker(scanner, stubOrders{}, create, noRepeat(reminders), noAssigners, silentLog(), pinnedNow)
	if err := w.Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}); err != nil {
		t.Fatalf("Work: %v", err)
	}
	if len(reminders.ByID) != 2 {
		t.Fatalf("reminders: %d (want 2)", len(reminders.ByID))
	}
	for _, r := range reminders.ByID {
		if r.Type() != reminder.TypeMatureLead {
			t.Fatalf("type: %q", r.Type())
		}
		if r.AssignedToMembershipID() != assignee {
			t.Fatalf("assignee: %q", r.AssignedToMembershipID())
		}
	}
}

func TestMatureLeadScanWorker_OneRunReachesEveryCandidate(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	reminders := remindertest.NewFakeRepository()
	tid := tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	assignee := "01923400-0000-7000-8000-aaaaaaaa0010"
	scanner := &stubScanner{}
	for range jobs.MatureLeadScanLimit + 1 {
		scanner.candidates = append(scanner.candidates, jobs.MatureLeadCandidate{
			TenantID: tid, LeadID: seedConvertedLead(t, leads, tid, assignee), AssignedToMembershipID: assignee,
		})
	}
	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
		func() reminder.ID { return reminder.ID(ids.NewV7().String()) })

	require.NoError(t, jobs.NewMatureLeadScanWorker(scanner, stubOrders{}, create, noRepeat(reminders), noAssigners, silentLog(), pinnedNow).
		Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}))

	require.Len(t, reminders.ByID, jobs.MatureLeadScanLimit+1)
}

func TestMatureLeadScanWorker_DuplicateIsIdempotent(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	reminders := remindertest.NewFakeRepository()
	tid := tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	assignee := "01923400-0000-7000-8000-aaaaaaaa0010"
	leadA := seedConvertedLead(t, leads, tid, assignee)

	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
		func() reminder.ID { return reminder.ID(ids.NewV7().String()) })

	scanner := &stubScanner{candidates: []jobs.MatureLeadCandidate{
		{TenantID: tid, LeadID: leadA, AssignedToMembershipID: assignee, ConvertedAt: pinnedNow().Add(-100 * 24 * time.Hour), MatureAfterDays: 90},
	}}
	w := jobs.NewMatureLeadScanWorker(scanner, stubOrders{}, create, noRepeat(reminders), noAssigners, silentLog(), pinnedNow)
	if err := w.Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}); err != nil {
		t.Fatalf("first Work: %v", err)
	}
	// Re-run the scan — the partial-unique-pending gate should make
	// this idempotent. (The fake repository mirrors the SQL adapter's
	// partial-unique behavior; see remindertest.FakeRepository.Add.)
	if err := w.Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}); err != nil {
		t.Fatalf("second Work: %v", err)
	}
	if len(reminders.ByID) != 1 {
		t.Fatalf("reminders: %d (want 1 after re-run)", len(reminders.ByID))
	}
}

func TestMatureLeadScanWorker_ScannerErrorPropagates(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	reminders := remindertest.NewFakeRepository()
	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
		func() reminder.ID { return reminder.ID(ids.NewV7().String()) })
	scanner := &stubScanner{err: errors.New("db down")}
	w := jobs.NewMatureLeadScanWorker(scanner, stubOrders{}, create, noRepeat(reminders), noAssigners, silentLog(), pinnedNow)
	err := w.Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{})
	if err == nil {
		t.Fatal("want scanner error to propagate to River")
	}
}

func TestMatureLeadScanWorker_LeadDisappearedIsLoggedNotErrored(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	reminders := remindertest.NewFakeRepository()
	tid := tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	assignee := "01923400-0000-7000-8000-aaaaaaaa0010"

	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
		func() reminder.ID { return reminder.ID(ids.NewV7().String()) })

	// Candidate references a lead that does NOT exist in the leads
	// fake (race between scan + reminder write). Worker logs + skips.
	scanner := &stubScanner{candidates: []jobs.MatureLeadCandidate{
		{TenantID: tid, LeadID: crmlead.ID("01923400-0000-7000-8000-aaaaaaaa0099"), AssignedToMembershipID: assignee, ConvertedAt: pinnedNow().Add(-100 * 24 * time.Hour), MatureAfterDays: 90},
	}}
	w := jobs.NewMatureLeadScanWorker(scanner, stubOrders{}, create, noRepeat(reminders), noAssigners, silentLog(), pinnedNow)
	if err := w.Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}); err != nil {
		t.Fatalf("Work: %v", err)
	}
	if len(reminders.ByID) != 0 {
		t.Fatalf("no reminders should be minted on missing-lead; got %d", len(reminders.ByID))
	}
}

// A raised reminder is due at once, so the salesperson is told when it is raised.
func TestMatureLeadScanWorker_ARaisedReminderIsDueAtOnce(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	reminders := remindertest.NewFakeRepository()
	tid := tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	assignee := "01923400-0000-7000-8000-aaaaaaaa0010"
	lead := seedConvertedLead(t, leads, tid, assignee)
	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
		func() reminder.ID { return reminder.ID(ids.NewV7().String()) })
	scanner := &stubScanner{candidates: []jobs.MatureLeadCandidate{
		{TenantID: tid, LeadID: lead, AssignedToMembershipID: assignee, ConvertedAt: pinnedNow().AddDate(0, 0, -31), MatureAfterDays: 30},
	}}

	if err := jobs.NewMatureLeadScanWorker(scanner, stubOrders{}, create, noRepeat(reminders), noAssigners, silentLog(), pinnedNow).Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}); err != nil {
		t.Fatalf("Work: %v", err)
	}

	if len(reminders.ByID) != 1 {
		t.Fatalf("reminders: %d (want 1)", len(reminders.ByID))
	}
	for _, r := range reminders.ByID {
		if want := pinnedNow(); !r.DueAt().Equal(want) {
			t.Fatalf("due %v, want %v", r.DueAt(), want)
		}
	}
}

func TestMatureLeadScanWorker_ARaiseFollowsTheLastOrder(t *testing.T) {
	t.Parallel()
	daysAgo := func(n int) time.Time { return pinnedNow().AddDate(0, 0, -n) }
	for name, tc := range map[string]struct {
		lastOrder  time.Time // zero: never ordered
		lastRaised time.Time // zero: never raised
		wantNote   string    // empty: no reminder
	}{
		"never ordered":                        {wantNote: "converted 2025-04-28; no order yet"},
		"never ordered, already raised":        {lastRaised: daysAgo(5)},
		"never ordered, an interval later":     {lastRaised: daysAgo(90), wantNote: "converted 2025-04-28; no order yet"},
		"ordered within the threshold":         {lastOrder: daysAgo(10)},
		"ordered before the threshold":         {lastOrder: daysAgo(100), wantNote: "last order 2026-02-22; none since"},
		"already raised for this quiet spell":  {lastOrder: daysAgo(100), lastRaised: daysAgo(5)},
		"still quiet an interval later":        {lastOrder: daysAgo(300), lastRaised: daysAgo(91), wantNote: "last order 2025-08-06; none since"},
		"quiet again after a newer order":      {lastOrder: daysAgo(100), lastRaised: daysAgo(200), wantNote: "last order 2026-02-22; none since"},
		"ordered again since the last raising": {lastOrder: daysAgo(1), lastRaised: daysAgo(200)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leads := crmleadtest.NewFakeRepository()
			reminders := remindertest.NewFakeRepository()
			tid := tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0001")
			assignee := "01923400-0000-7000-8000-aaaaaaaa0010"
			lead := seedConvertedLead(t, leads, tid, assignee)
			orders := stubOrders{last: map[string]time.Time{}}
			if !tc.lastOrder.IsZero() {
				orders.last[lead.String()] = tc.lastOrder
			}
			create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
				func() reminder.ID { return reminder.ID(ids.NewV7().String()) })
			scanner := &stubScanner{candidates: []jobs.MatureLeadCandidate{{
				TenantID: tid, LeadID: lead, AssignedToMembershipID: assignee,
				ConvertedAt: daysAgo(400), LastRaisedAt: tc.lastRaised, MatureAfterDays: 90,
			}}}

			require.NoError(t, jobs.NewMatureLeadScanWorker(scanner, orders, create, noRepeat(reminders), noAssigners, silentLog(), pinnedNow).
				Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}))

			notes := []string{}
			for _, r := range reminders.ByID {
				notes = append(notes, r.Notes())
			}
			if tc.wantNote == "" {
				require.Empty(t, notes)
				return
			}
			require.Equal(t, []string{"reorder follow-up: " + tc.wantNote}, notes)
		})
	}
}

func TestMatureLeadScanWorker_OrderReadErrorPropagates(t *testing.T) {
	t.Parallel()
	create := command.NewCreateReminderHandler(crmleadtest.NewFakeRepository(), remindertest.NewFakeRepository(),
		crmleadtest.InlineTenantUoW{}, pinnedNow, func() reminder.ID { return reminder.ID(ids.NewV7().String()) })
	scanner := &stubScanner{candidates: []jobs.MatureLeadCandidate{{
		TenantID: "01923400-0000-7000-8000-aaaaaaaa0001", LeadID: "01923400-0000-7000-8000-aaaaaaaa0099",
	}}}
	down := errors.New("orders down")

	err := jobs.NewMatureLeadScanWorker(scanner, stubOrders{err: down}, create, noRepeat(remindertest.NewFakeRepository()), noAssigners, silentLog(), pinnedNow).
		Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{})

	require.ErrorIs(t, err, down)
}

// The quiet spell after the last order is measured in the company's own days, not a fixed number.
func TestMatureLeadScanWorker_LastOrderIsJudgedByTheCompanysDays(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		days, lastOrderAgo, want int
	}{
		"quiet for longer than a short spell": {days: 30, lastOrderAgo: 40, want: 1},
		"still inside a long spell":           {days: 180, lastOrderAgo: 100, want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leads := crmleadtest.NewFakeRepository()
			reminders := remindertest.NewFakeRepository()
			tid := tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0001")
			assignee := "01923400-0000-7000-8000-aaaaaaaa0010"
			lead := seedConvertedLead(t, leads, tid, assignee)
			create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
				func() reminder.ID { return reminder.ID(ids.NewV7().String()) })
			scanner := &stubScanner{candidates: []jobs.MatureLeadCandidate{{
				TenantID: tid, LeadID: lead, AssignedToMembershipID: assignee,
				ConvertedAt: pinnedNow().AddDate(0, 0, -400), MatureAfterDays: tc.days,
			}}}
			orders := stubOrders{last: map[string]time.Time{lead.String(): pinnedNow().AddDate(0, 0, -tc.lastOrderAgo)}}

			require.NoError(t, jobs.NewMatureLeadScanWorker(scanner, orders, create, noRepeat(reminders), noAssigners, silentLog(), pinnedNow).
				Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}))

			require.Len(t, reminders.ByID, tc.want)
		})
	}
}

func noRepeat(reminders reminder.Repository) command.RepeatReminderHandler {
	return command.NewRepeatReminderHandler(reminders, pinnedNow)
}

// stubAssigners is the test-side [jobs.LeadAssignerReader].
type stubAssigners []memberid.ID

func (s stubAssigners) LeadAssigners(context.Context, tenancy.ID) ([]memberid.ID, error) {
	return s, nil
}

var noAssigners = stubAssigners(nil)

// A reminder nobody acted on is not doubled: it becomes due again, so its notice goes out again.
func TestMatureLeadScanWorker_AStillPendingReminderIsRepeatedNotDoubled(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	reminders := remindertest.NewFakeRepository()
	tid := tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	assignee := "01923400-0000-7000-8000-aaaaaaaa0010"
	lead := seedConvertedLead(t, leads, tid, assignee)
	raised := pinnedNow().AddDate(0, 0, -30)
	id := reminder.ID(ids.NewV7().String())
	old, err := reminder.NewMatureLeadReminder(id, tid, lead, assignee, raised, "old", raised)
	require.NoError(t, err)
	require.True(t, old.MarkDueNotified(raised))
	require.NoError(t, reminders.Add(t.Context(), old))
	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
		func() reminder.ID { return reminder.ID(ids.NewV7().String()) })
	scanner := &stubScanner{candidates: []jobs.MatureLeadCandidate{{
		TenantID: tid, LeadID: lead, AssignedToMembershipID: assignee, ConvertedAt: pinnedNow().AddDate(0, 0, -400),
		MatureAfterDays: 30, LastRaisedAt: raised, PendingReminderID: id,
	}}}

	require.NoError(t, jobs.NewMatureLeadScanWorker(scanner, stubOrders{}, create, noRepeat(reminders), noAssigners, silentLog(), pinnedNow).
		Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}))

	require.Len(t, reminders.ByID, 1)
	got, err := reminders.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	require.Equal(t, pinnedNow(), got.DueAt())
	require.True(t, got.MarkDueNotified(pinnedNow()), "the notice is raised again")
}

// A customer nobody owns is put in the hands of whoever distributes leads, not dropped.
func TestMatureLeadScanWorker_AnUnassignedCustomerGoesToALeadDistributor(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	reminders := remindertest.NewFakeRepository()
	tid := tenancy.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	distributor := memberid.ID("01923400-0000-7000-8000-aaaaaaaa0020")
	lead := seedConvertedLead(t, leads, tid, "01923400-0000-7000-8000-aaaaaaaa0010")
	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
		func() reminder.ID { return reminder.ID(ids.NewV7().String()) })
	scanner := &stubScanner{candidates: []jobs.MatureLeadCandidate{{
		TenantID: tid, LeadID: lead, ConvertedAt: pinnedNow().AddDate(0, 0, -400), MatureAfterDays: 30,
	}}}

	require.NoError(t, jobs.NewMatureLeadScanWorker(scanner, stubOrders{}, create, noRepeat(reminders), stubAssigners{distributor}, silentLog(), pinnedNow).
		Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}))

	require.Len(t, reminders.ByID, 1)
	for _, r := range reminders.ByID {
		require.Equal(t, distributor.String(), r.AssignedToMembershipID())
	}
}
