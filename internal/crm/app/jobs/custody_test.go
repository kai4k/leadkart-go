package jobs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ADR 0076 L4: while a reminder's assignee has left, the nearest active manager is responsible for it,
// written on the reminder row itself. The mature-lead scan writes it at creation; the custody sweep
// keeps rows current when a member leaves, returns, or their manager changes.

const (
	leaverID  = "01923400-0000-7000-8000-aaaaaaaa00a1"
	managerID = "01923400-0000-7000-8000-aaaaaaaa00a2"
	activeID  = "01923400-0000-7000-8000-aaaaaaaa00a3"
)

// fakeDirectory is the part of the reporting tree the custody needs.
type fakeDirectory struct {
	left    []string
	manager map[string]string
	asked   int
}

func (d *fakeDirectory) LeftMemberIDs(context.Context, tenancy.ID) ([]string, error) {
	d.asked++
	return d.left, nil
}

func (d *fakeDirectory) EffectiveManager(_ context.Context, _ tenancy.ID, member string) (string, error) {
	return d.manager[member], nil
}

func TestMatureLeadScan_ALeaversReminderIsWrittenToTheirManager(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	reminders := remindertest.NewFakeRepository()
	tid := tenant.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	leaverLead := seedConvertedLead(t, leads, tid, leaverID)
	activeLead := seedConvertedLead(t, leads, tid, activeID)
	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, pinnedNow,
		func() reminder.ID { return reminder.ID(ids.NewV7().String()) })
	scanner := &stubScanner{candidates: []jobs.MatureLeadCandidate{
		{TenantID: tid, LeadID: leaverLead, AssignedToMembershipID: leaverID, ConvertedAt: pinnedNow().Add(-100 * 24 * time.Hour)},
		{TenantID: tid, LeadID: activeLead, AssignedToMembershipID: activeID, ConvertedAt: pinnedNow().Add(-100 * 24 * time.Hour)},
	}}
	dir := &fakeDirectory{left: []string{leaverID}, manager: map[string]string{leaverID: managerID}}
	w := jobs.NewMatureLeadScanWorker(scanner, create, silentLog(), pinnedNow).WithCustody(dir)
	if err := w.Work(t.Context(), &river.Job[jobs.MatureLeadScanJob]{}); err != nil {
		t.Fatal(err)
	}
	if len(reminders.ByID) != 2 {
		t.Fatalf("reminders: %d, want 2", len(reminders.ByID))
	}
	for _, r := range reminders.ByID {
		switch r.LeadID() {
		case leaverLead:
			if r.AssignedToMembershipID() != leaverID || r.ResponsibleMembershipID() != managerID {
				t.Errorf("leaver's reminder: assignee %q responsible %q, want the leaver kept as assignee and %q responsible", r.AssignedToMembershipID(), r.ResponsibleMembershipID(), managerID)
			}
		case activeLead:
			if r.ResponsibleMembershipID() != "" {
				t.Errorf("an active member's reminder has a stand-in %q", r.ResponsibleMembershipID())
			}
		}
	}
	if dir.asked != 1 {
		t.Errorf("the leavers list is read once per tenant per run, asked %d times", dir.asked)
	}
}

type stubCustodyStore struct {
	holders []jobs.PendingHolder
	set     []jobs.PendingHolder // what SetResponsible was called with (Responsible = the new value)
	err     error
}

func (s *stubCustodyStore) PendingHolders(context.Context) ([]jobs.PendingHolder, error) {
	return s.holders, s.err
}

func (s *stubCustodyStore) SetResponsible(_ context.Context, tid tenant.ID, assignee, responsible string) (int, error) {
	s.set = append(s.set, jobs.PendingHolder{TenantID: tid, Assignee: assignee, Responsible: responsible})
	return 1, nil
}

func TestReminderCustodySweep_KeepsStandInsCurrent(t *testing.T) {
	t.Parallel()
	tid := tenant.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	returned := "01923400-0000-7000-8000-aaaaaaaa00a4" // active again, still carries an old stand-in
	settled := "01923400-0000-7000-8000-aaaaaaaa00a5"  // already stood in for correctly
	newcomer := "01923400-0000-7000-8000-aaaaaaaa00a6" // left since the last sweep
	store := &stubCustodyStore{holders: []jobs.PendingHolder{
		{TenantID: tid, Assignee: returned, Responsible: managerID},
		{TenantID: tid, Assignee: settled, Responsible: managerID},
		{TenantID: tid, Assignee: newcomer},
		{TenantID: tid, Assignee: activeID},
	}}
	dir := &fakeDirectory{
		left:    []string{settled, newcomer},
		manager: map[string]string{settled: managerID, newcomer: managerID},
	}
	w := jobs.NewReminderCustodyWorker(store, dir, silentLog())
	if err := w.Work(t.Context(), &river.Job[jobs.ReminderCustodyJob]{}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{returned: "", newcomer: managerID}
	if len(store.set) != len(want) {
		t.Fatalf("writes %+v, want only %v", store.set, want)
	}
	for _, s := range store.set {
		if got, ok := want[s.Assignee]; !ok || got != s.Responsible {
			t.Errorf("wrote %+v, want responsible %q", s, got)
		}
	}
}

func TestReminderCustodySweep_AStoreFailureIsAnError(t *testing.T) {
	t.Parallel()
	w := jobs.NewReminderCustodyWorker(&stubCustodyStore{err: errors.New("db down")}, &fakeDirectory{}, silentLog())
	if err := w.Work(t.Context(), &river.Job[jobs.ReminderCustodyJob]{}); err == nil {
		t.Fatal("a failed read of the pending reminders must fail the job so river retries it")
	}
}

// ADR 0079: an inactive member is still with the company and keeps their reminders; the refresh
// treats a current member (Active or Inactive) as no leaver and clears any stand-in.
func TestCustody_InactiveMemberKeepsReminders(t *testing.T) {
	t.Parallel()
	store := &stubCustodyStore{}
	dir := refreshDirectory{current: map[string]bool{leaverID: true}, manager: map[string]string{leaverID: managerID}}
	_, err := jobs.NewCustodyRefresher(store, dir).Refresh(t.Context(), "01923400-0000-7000-8000-aaaaaaaa0001", leaverID)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if len(store.set) != 1 || store.set[0].Responsible != "" {
		t.Fatalf("wrote %+v, want the stand-in cleared for an inactive member", store.set)
	}
}
