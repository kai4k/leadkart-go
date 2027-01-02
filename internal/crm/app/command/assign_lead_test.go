package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
)

func fixedTime() time.Time {
	return time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC)
}

// scopeAll is a whole-company caller; with everyoneActive every target passes the W5 rule.
var scopeAll = leadscope.All()

// everyoneActive is a command.CurrentMemberChecker for which every member is still with the company.
type everyoneActive struct{}

func (everyoneActive) IsCurrentMember(context.Context, tenancy.ID, string) (bool, error) {
	return true, nil
}

func TestAssignLead_FirstAssignment(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	history := newFakeHistory()
	id := seedLead(t, leads)
	h := command.NewAssignLeadHandler(leads, history, newFakeReminders(), fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	out, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: "01923400-0000-7000-8000-cccccccc0004", AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006", Scope: scopeAll,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if out.AssignmentID == "" {
		t.Fatal("AssignmentID should be set")
	}
	// Lead's mirrored assignee should match.
	got, _ := leads.GetByID(t.Context(), testTenantID, id)
	if got.AssigneeMembershipID() != "01923400-0000-7000-8000-cccccccc0004" {
		t.Fatalf("lead.assignee: %q", got.AssigneeMembershipID())
	}
	// History row written.
	rows := history.ForLead(testTenantID, id)
	if len(rows) != 1 {
		t.Fatalf("history rows: %d", len(rows))
	}
	if rows[0].AssigneeMembershipID() != "01923400-0000-7000-8000-cccccccc0004" || rows[0].PreviousAssignee() != "" {
		t.Fatalf("history row fields: %+v", rows[0])
	}
}

func TestAssignLead_IdempotentSelfAssignWritesNoHistory(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	history := newFakeHistory()
	id := seedLead(t, leads)
	h := command.NewAssignLeadHandler(leads, history, newFakeReminders(), fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: "01923400-0000-7000-8000-cccccccc0004", AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006", Scope: scopeAll,
	}); err != nil {
		t.Fatalf("first: %v", err)
	}
	// Self-assign — must NOT write a new history row.
	out, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: "01923400-0000-7000-8000-cccccccc0004", AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006", Scope: scopeAll,
	})
	if err != nil {
		t.Fatalf("self: %v", err)
	}
	if out.AssignmentID != "" {
		t.Fatalf("self-assign should return zero AssignmentID, got %q", out.AssignmentID)
	}
	rows := history.ForLead(testTenantID, id)
	if len(rows) != 1 {
		t.Fatalf("history rows after self-assign: %d (want 1)", len(rows))
	}
}

func TestAssignLead_Reassignment(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	history := newFakeHistory()
	id := seedLead(t, leads)
	h := command.NewAssignLeadHandler(leads, history, newFakeReminders(), fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: "01923400-0000-7000-8000-cccccccc0004", AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006", Scope: scopeAll,
	}); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: "01923400-0000-7000-8000-cccccccc0005", AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006", Reason: "rebalance", Scope: scopeAll,
	}); err != nil {
		t.Fatalf("second: %v", err)
	}
	rows := history.ForLead(testTenantID, id)
	if len(rows) != 2 {
		t.Fatalf("history rows: %d", len(rows))
	}
	// Find the second-write row + assert previous_assignee is mem-A.
	var reassign *struct{ prev, assignee, reason string }
	for _, r := range rows {
		if r.AssigneeMembershipID() == "01923400-0000-7000-8000-cccccccc0005" {
			reassign = &struct{ prev, assignee, reason string }{r.PreviousAssignee(), r.AssigneeMembershipID(), r.Reason()}
		}
	}
	if reassign == nil || reassign.prev != "01923400-0000-7000-8000-cccccccc0004" || reassign.reason != "rebalance" {
		t.Fatalf("reassign row: %+v", reassign)
	}
}

func TestAssignLead_NotFound(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	history := newFakeHistory()
	h := command.NewAssignLeadHandler(leads, history, newFakeReminders(), fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	_, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: "nope", AssigneeMembershipID: "01923400-0000-7000-8000-cccccccc0004", AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006", Scope: scopeAll,
	})
	if !errors.Is(err, command.ErrLeadNotFound) {
		t.Fatalf("want ErrLeadNotFound, got %v", err)
	}
}

// ADR 0076 W6: a converted lead (a customer) changes hands like any other.
func TestAssignLead_ConvertedLeadChangesHands(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	history := newFakeHistory()
	id := seedLead(t, leads)
	convert := command.NewConvertLeadHandler(leads, fixedTime)
	if err := convert.Handle(t.Context(), command.ConvertLeadCommand{TenantID: testTenantID, LeadID: id, ConvertedByMembershipID: "01923400-0000-7000-8000-cccccccc000a"}); err != nil {
		t.Fatalf("convert: %v", err)
	}
	h := command.NewAssignLeadHandler(leads, history, newFakeReminders(), fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: "01923400-0000-7000-8000-cccccccc0004", AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006", Scope: scopeAll,
	}); err != nil {
		t.Fatalf("assign a converted lead: %v", err)
	}
	got, _ := leads.GetByID(t.Context(), testTenantID, id)
	if got.AssigneeMembershipID() != "01923400-0000-7000-8000-cccccccc0004" || got.Stage() != crmlead.StageConverted {
		t.Fatalf("assignee %q stage %s", got.AssigneeMembershipID(), got.Stage())
	}
}

const (
	memLeaver = "01923400-0000-7000-8000-cccccccc00a1"
	memHeir   = "01923400-0000-7000-8000-cccccccc00a2"
	memActor  = "01923400-0000-7000-8000-cccccccc00a3"
)

// ADR 0076 W5 + W2: the scope answer (404) comes before the target answer (422), and a refused
// target changes nothing.
func TestAssignLead_TargetMustBeEligible_AfterTheScopeCheck(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	history := newFakeHistory()
	id := seedLead(t, leads)
	nobodyCurrent := currentMembers{}
	h := command.NewAssignLeadHandler(leads, history, newFakeReminders(), fakeUoW{}, nobodyCurrent, fixedTime, newTestHistoryID)

	_, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memHeir, AssignedByMembershipID: memActor,
		Scope: scopeAll, OnlyAssignedTo: []string{memLeaver}, // the lead is unassigned: outside this scope
	})
	if !errors.Is(err, command.ErrLeadNotFound) {
		t.Fatalf("out of scope and ineligible: %v, want ErrLeadNotFound (404 before 422)", err)
	}
	_, err = h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memHeir, AssignedByMembershipID: memActor,
		Scope: scopeAll,
	})
	if !errors.Is(err, command.ErrAssigneeNotEligible) {
		t.Fatalf("ineligible target: %v, want ErrAssigneeNotEligible", err)
	}
	got, _ := leads.GetByID(t.Context(), testTenantID, id)
	rows := history.ForLead(testTenantID, id)
	if got.AssigneeMembershipID() != "" || len(rows) != 0 {
		t.Fatalf("a refused target changed state: assignee %q, history rows %d", got.AssigneeMembershipID(), len(rows))
	}
}

// ADR 0079: an inactive member (switched off, still with the company) is a current member, so an
// all-scope caller may hand them a lead.
func TestAssignLead_InactiveOwnerAccepted(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	id := seedLead(t, leads)
	inactiveOwner := memHeir
	h := command.NewAssignLeadHandler(leads, newFakeHistory(), newFakeReminders(), fakeUoW{}, currentMembers{inactiveOwner: true}, fixedTime, newTestHistoryID)
	_, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: inactiveOwner, AssignedByMembershipID: memActor, Scope: scopeAll,
	})
	require.NoError(t, err)
	got, _ := leads.GetByID(t.Context(), testTenantID, id)
	require.Equal(t, inactiveOwner, got.AssigneeMembershipID())
}

// A member who has left is not current: the same refusal as an unknown id (W5).
func TestAssignLead_LeftOwnerRefused(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	id := seedLead(t, leads)
	h := command.NewAssignLeadHandler(leads, newFakeHistory(), newFakeReminders(), fakeUoW{}, currentMembers{memHeir: true}, fixedTime, newTestHistoryID)
	_, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memLeaver, AssignedByMembershipID: memActor, Scope: scopeAll,
	})
	require.ErrorIs(t, err, command.ErrAssigneeNotEligible)
}

func TestNewAssignLeadHandler_NeedsTheMemberDirectory(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("the W5 check is never optional: a missing directory is a wiring error, not an open door")
		}
	}()
	command.NewAssignLeadHandler(newFakeLeads(), newFakeHistory(), newFakeReminders(), fakeUoW{}, nil, fixedTime, newTestHistoryID)
}

// Integration todo 3 (the shape of RG2-M5): the W5 check is never optional. A command that names
// no scope assigns to nobody, single or bulk, and changes nothing: it fails closed.
func TestAssignLead_WithoutAScope_FailsClosed(t *testing.T) {
	t.Parallel()
	w := newBulkWorld(t)
	id := seedLead(t, w.leads)
	_, err := w.assign.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memHeir, AssignedByMembershipID: memActor,
	})
	if !errors.Is(err, command.ErrAssigneeNotEligible) {
		t.Fatalf("assign with no scope: %v, want ErrAssigneeNotEligible", err)
	}
	_, err = w.bulk.Handle(t.Context(), command.BulkAssignLeadsCommand{
		TenantID: testTenantID, ToAssignee: memHeir, ActedBy: memActor, Reason: "r", LeadIDs: []crmlead.ID{id},
	})
	if !errors.Is(err, command.ErrAssigneeNotEligible) {
		t.Fatalf("bulk assign with no scope: %v, want ErrAssigneeNotEligible", err)
	}
	if got, _ := w.leads.GetByID(t.Context(), testTenantID, id); got.AssigneeMembershipID() != "" || len(w.history.ForLead(testTenantID, id)) != 0 {
		t.Fatalf("a refused assignment changed state: assignee %q", got.AssigneeMembershipID())
	}
}

// ADR 0076 W7: in the same transaction, the leaver's pending reminders on the lead follow it;
// a reminder on another lead or one that is already finished stays put.
func TestAssignLead_PendingRemindersFollowTheLead(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	id, other := seedLead(t, leads), seedLead(t, leads)
	h := command.NewAssignLeadHandler(leads, newFakeHistory(), reminders, fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memLeaver, AssignedByMembershipID: memActor, Scope: scopeAll}); err != nil {
		t.Fatal(err)
	}
	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	mk := func(lead crmlead.ID) reminder.ID {
		out, err := create.Handle(t.Context(), command.CreateReminderCommand{TenantID: testTenantID, LeadID: lead, AssignedToMembershipID: memLeaver, CreatedByMembershipID: memActor, Type: reminder.TypeManual, DueAt: dueAt()})
		if err != nil {
			t.Fatal(err)
		}
		return out.ReminderID
	}
	follows, elsewhere, finished := mk(id), mk(other), mk(id)
	if err := command.NewCancelReminderHandler(reminders, leads, fixedTime).Handle(t.Context(), command.CancelReminderCommand{TenantID: testTenantID, ReminderID: finished, CancelledByMembershipID: memActor, Reason: "done"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memHeir, AssignedByMembershipID: memActor, Reason: "handover", Scope: scopeAll}); err != nil {
		t.Fatal(err)
	}
	owner := func(r reminder.ID) string {
		got, _ := reminders.GetByID(t.Context(), testTenantID, r)
		return got.AssignedToMembershipID()
	}
	if owner(follows) != memHeir || owner(elsewhere) != memLeaver || owner(finished) != memLeaver {
		t.Fatalf("reminders: followed %q (want heir), other lead %q and finished %q (want leaver)", owner(follows), owner(elsewhere), owner(finished))
	}
}

// A reorder reminder of a customer nobody owned follows the customer to the first owner.
func TestAssignLead_TheReorderReminderFollowsAPoolCustomerToItsFirstOwner(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	id := seedLead(t, leads)
	rid := newTestReminderID()
	rem, err := reminder.NewMatureLeadReminder(rid, testTenantID, id, memActor, fixedTime(), "reorder follow-up", fixedTime())
	if err != nil {
		t.Fatal(err)
	}
	if err := reminders.Add(t.Context(), rem); err != nil {
		t.Fatal(err)
	}
	h := command.NewAssignLeadHandler(leads, newFakeHistory(), reminders, fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memHeir, AssignedByMembershipID: memActor, Scope: scopeAll}); err != nil {
		t.Fatal(err)
	}
	got, err := reminders.GetByID(t.Context(), testTenantID, rid)
	if err != nil {
		t.Fatal(err)
	}
	if got.AssignedToMembershipID() != memHeir {
		t.Fatalf("assignee %q, want the new owner", got.AssignedToMembershipID())
	}
}

// staleListReminders serves the reminder list from a snapshot taken at the first call, as the
// adapter did when it listed on a second connection that could not see the transaction's own
// uncommitted moves. A loop that restarts from the first page on every pass would see the same
// 200 rows forever; the call cap turns that livelock into a failure.
type staleListReminders struct {
	*remindertest.FakeRepository
	snapshot []*reminder.Reminder
	calls    int
}

func (s *staleListReminders) ListPagePending(ctx context.Context, tid tenancy.ID, f reminder.PendingFilter, c pagination.Cursor, size int) (pagination.Page[*reminder.Reminder], error) {
	s.calls++
	if s.snapshot == nil {
		all, err := s.FakeRepository.ListPagePending(ctx, tid, f, pagination.Cursor{}, 100000)
		if err != nil {
			return pagination.Page[*reminder.Reminder]{}, err
		}
		s.snapshot = all.Items
	}
	if s.calls > 20 {
		return pagination.Page[*reminder.Reminder]{}, nil
	}
	start := 0
	if c.ID != "" {
		for i, r := range s.snapshot {
			if r.ID().String() == c.ID {
				start = i + 1
			}
		}
	}
	end := min(start+size, len(s.snapshot))
	page := pagination.Page[*reminder.Reminder]{Items: s.snapshot[start:end], HasMore: end < len(s.snapshot)}
	if page.HasMore {
		last := page.Items[len(page.Items)-1]
		next, err := pagination.Encode(pagination.Cursor{SortValue: last.DueAt(), ID: last.ID().String()}, pagination.BindTenant(pagination.ListCrmPendingReminders, testTenantID))
		if err != nil {
			return pagination.Page[*reminder.Reminder]{}, err
		}
		page.NextCursor = next
	}
	return page, nil
}

// Review G4 lifecycle I-1: with more than one page of pending reminders the move pages with an
// advancing keyset cursor, so it terminates and moves every one (it never restarts from page one).
func TestAssignLead_MovesMoreRemindersThanOnePage(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	fake := newFakeReminders()
	reminders := &staleListReminders{FakeRepository: fake}
	id := seedLead(t, leads)
	h := command.NewAssignLeadHandler(leads, newFakeHistory(), reminders, fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memLeaver, AssignedByMembershipID: memActor, Scope: scopeAll}); err != nil {
		t.Fatal(err)
	}
	*reminders = staleListReminders{FakeRepository: fake} // count only the hand-over's list calls
	create := command.NewCreateReminderHandler(leads, fake, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	const total = 2*pagination.MaxPageSize + 50
	for range total {
		if _, err := create.Handle(t.Context(), command.CreateReminderCommand{TenantID: testTenantID, LeadID: id, AssignedToMembershipID: memLeaver, CreatedByMembershipID: memActor, Type: reminder.TypeManual, DueAt: dueAt()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memHeir, AssignedByMembershipID: memActor, Reason: "handover", Scope: scopeAll}); err != nil {
		t.Fatal(err)
	}
	moved := 0
	for _, r := range fake.ByID {
		if r.AssignedToMembershipID() == memHeir {
			moved++
		}
	}
	if moved != total || reminders.calls > 5 {
		t.Fatalf("moved %d of %d reminders in %d list calls (want all, at most 5 calls)", moved, total, reminders.calls)
	}
}

// finishesBeforeLock finishes (cancels) every reminder the instant its row is locked for the move,
// the way a rep sending or cancelling it between the move's list and its lock does.
type finishesBeforeLock struct{ *remindertest.FakeRepository }

func (f finishesBeforeLock) UpdateByID(ctx context.Context, tid tenancy.ID, id reminder.ID, fn func(*reminder.Reminder) (bool, error)) error {
	return f.FakeRepository.UpdateByID(ctx, tid, id, func(r *reminder.Reminder) (bool, error) {
		if err := r.Cancel(memActor, "done", fixedTime()); err != nil {
			return false, err
		}
		return fn(r)
	})
}

// Review G4 final I-3: a reminder finished (or moved) between the list and the lock is skipped,
// like the Tasks twin does. It never fails the assignment, and so never rolls back a bulk call.
func TestAssignLead_ReminderFinishedBetweenListAndLockIsSkipped(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	fake := newFakeReminders()
	id := seedLead(t, leads)
	h := command.NewAssignLeadHandler(leads, newFakeHistory(), finishesBeforeLock{fake}, fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memLeaver, AssignedByMembershipID: memActor, Scope: scopeAll}); err != nil {
		t.Fatal(err)
	}
	create := command.NewCreateReminderHandler(leads, fake, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	out, err := create.Handle(t.Context(), command.CreateReminderCommand{TenantID: testTenantID, LeadID: id, AssignedToMembershipID: memLeaver, CreatedByMembershipID: memActor, Type: reminder.TypeManual, DueAt: dueAt()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Handle(t.Context(), command.AssignLeadCommand{TenantID: testTenantID, LeadID: id, AssigneeMembershipID: memHeir, AssignedByMembershipID: memActor, Reason: "handover", Scope: scopeAll}); err != nil {
		t.Fatalf("the assignment must succeed although the reminder finished meanwhile: %v", err)
	}
	got, _ := fake.GetByID(t.Context(), testTenantID, out.ReminderID)
	if got.AssignedToMembershipID() != memLeaver {
		t.Fatalf("a finished reminder stays with %q, got %q", memLeaver, got.AssignedToMembershipID())
	}
}

// ----- Input validation -----------------------------------------------------

func TestAssignLead_InputValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cmd  command.AssignLeadCommand
	}{
		{
			"zero tenant id",
			command.AssignLeadCommand{TenantID: tenancy.ID(""), LeadID: crmlead.ID("01923400-0000-7000-8000-cccccccc0001"), AssigneeMembershipID: "01923400-0000-7000-8000-cccccccc0004", AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006"},
		},
		{
			"zero lead id",
			command.AssignLeadCommand{TenantID: testTenantID, LeadID: crmlead.ID(""), AssigneeMembershipID: "01923400-0000-7000-8000-cccccccc0004", AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006"},
		},
		{
			"empty assignee membership id",
			command.AssignLeadCommand{TenantID: testTenantID, LeadID: crmlead.ID("01923400-0000-7000-8000-cccccccc0001"), AssigneeMembershipID: "", AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006"},
		},
		{
			"empty assigned-by membership id",
			command.AssignLeadCommand{TenantID: testTenantID, LeadID: crmlead.ID("01923400-0000-7000-8000-cccccccc0001"), AssigneeMembershipID: "01923400-0000-7000-8000-cccccccc0004", AssignedByMembershipID: ""},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := command.NewAssignLeadHandler(newFakeLeads(), newFakeHistory(), newFakeReminders(), fakeUoW{}, everyoneActive{}, fixedTime, newTestHistoryID)
			_, err := h.Handle(t.Context(), tc.cmd)
			if err == nil {
				t.Fatal("want input-validation error, got nil")
			}
		})
	}
}

// ----- History factory rejection wrapping ----------------------------------

// historyIDFactoryEmpty returns the zero-value assignmenthistory.ID. The
// downstream assignmenthistory.New ctor MUST reject this with ErrInvalid;
// the handler wraps that into "crm assign: history factory: ...".
func historyIDFactoryEmpty() assignmenthistory.ID { return assignmenthistory.ID("") }

func TestAssignLead_HistoryFactoryRejection_Wrapped(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	history := newFakeHistory()
	id := seedLead(t, leads)
	// Inject the empty-ID factory so the assignmenthistory.New ctor fires
	// its "id required" branch. Verifies the handler's "history factory"
	// wrap path is exercised (this branch was previously untested).
	h := command.NewAssignLeadHandler(leads, history, newFakeReminders(), fakeUoW{}, everyoneActive{}, fixedTime, historyIDFactoryEmpty)
	_, err := h.Handle(t.Context(), command.AssignLeadCommand{
		TenantID: testTenantID, LeadID: id,
		AssigneeMembershipID:   "01923400-0000-7000-8000-cccccccc0004",
		AssignedByMembershipID: "01923400-0000-7000-8000-cccccccc0006", Scope: scopeAll,
	})
	if err == nil {
		t.Fatal("want history-factory error, got nil")
	}
	if !errors.Is(err, assignmenthistory.ErrInvalid) {
		t.Fatalf("want assignmenthistory.ErrInvalid wrapped, got %v", err)
	}
}
