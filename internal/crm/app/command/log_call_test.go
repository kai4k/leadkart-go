package command_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"testing"
)

func TestLogCall_HappyPath(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	calls := newFakeCallLogs()
	id := seedLead(t, leads)
	h := command.NewLogCallHandler(leads, calls, crmleadtest.InlineTenantUoW{}, fixedTime, newTestCallID)
	out, err := h.Handle(t.Context(), command.LogCallCommand{
		TenantID: testTenantID, LeadID: id, Outcome: calllog.OutcomeInterested, Notes: "warm prospect", LoggedByMembershipID: "01923400-0000-7000-8000-cccccccc0004",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if out.CallID.IsZero() {
		t.Fatal("CallID should be set")
	}
	rows := calls.ForLead(testTenantID, id)
	if len(rows) != 1 {
		t.Fatalf("calls rows: %d", len(rows))
	}
}

func TestLogCall_NotFound(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	calls := newFakeCallLogs()
	h := command.NewLogCallHandler(leads, calls, crmleadtest.InlineTenantUoW{}, fixedTime, newTestCallID)
	_, err := h.Handle(t.Context(), command.LogCallCommand{
		TenantID: testTenantID, LeadID: "missing", Outcome: calllog.OutcomeConnected, LoggedByMembershipID: "01923400-0000-7000-8000-cccccccc0004",
	})
	if !errors.Is(err, command.ErrLeadNotFound) {
		t.Fatalf("want ErrLeadNotFound, got %v", err)
	}
}

func TestLogCall_RefusesTerminalLead(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	calls := newFakeCallLogs()
	id := seedLead(t, leads)
	convert := command.NewConvertLeadHandler(leads, fixedTime)
	if err := convert.Handle(t.Context(), command.ConvertLeadCommand{TenantID: testTenantID, LeadID: id, ConvertedByMembershipID: "01923400-0000-7000-8000-cccccccc000a"}); err != nil {
		t.Fatalf("convert: %v", err)
	}
	h := command.NewLogCallHandler(leads, calls, crmleadtest.InlineTenantUoW{}, fixedTime, newTestCallID)
	_, err := h.Handle(t.Context(), command.LogCallCommand{
		TenantID: testTenantID, LeadID: id, Outcome: calllog.OutcomeConnected, LoggedByMembershipID: "01923400-0000-7000-8000-cccccccc0004",
	})
	if !errors.Is(err, command.ErrLeadTerminal) {
		t.Fatalf("want ErrLeadTerminal, got %v", err)
	}
}

// ----- Input validation -----------------------------------------------------

func TestLogCall_RejectsZeroTenantID(t *testing.T) {
	t.Parallel()
	h := command.NewLogCallHandler(newFakeLeads(), newFakeCallLogs(), crmleadtest.InlineTenantUoW{}, fixedTime, newTestCallID)
	_, err := h.Handle(t.Context(), command.LogCallCommand{
		TenantID: tenancy.ID(""), LeadID: crmlead.ID("01923400-0000-7000-8000-cccccccc0001"),
		Outcome: calllog.OutcomeConnected, LoggedByMembershipID: "01923400-0000-7000-8000-cccccccc0004",
	})
	if err == nil {
		t.Fatal("want input-validation error on zero TenantID")
	}
}

func TestLogCall_RejectsZeroLeadID(t *testing.T) {
	t.Parallel()
	h := command.NewLogCallHandler(newFakeLeads(), newFakeCallLogs(), crmleadtest.InlineTenantUoW{}, fixedTime, newTestCallID)
	_, err := h.Handle(t.Context(), command.LogCallCommand{
		TenantID: testTenantID, LeadID: crmlead.ID(""),
		Outcome: calllog.OutcomeConnected, LoggedByMembershipID: "01923400-0000-7000-8000-cccccccc0004",
	})
	if err == nil {
		t.Fatal("want input-validation error on zero LeadID")
	}
}

func TestLogCall_RejectsEmptyLoggedByMembershipID(t *testing.T) {
	t.Parallel()
	h := command.NewLogCallHandler(newFakeLeads(), newFakeCallLogs(), crmleadtest.InlineTenantUoW{}, fixedTime, newTestCallID)
	_, err := h.Handle(t.Context(), command.LogCallCommand{
		TenantID: testTenantID, LeadID: crmlead.ID("01923400-0000-7000-8000-cccccccc0001"),
		Outcome: calllog.OutcomeConnected, LoggedByMembershipID: "",
	})
	if err == nil {
		t.Fatal("want input-validation error on empty LoggedByMembershipID")
	}
}

// ----- Factory + persist wrapping ------------------------------------------

func TestLogCall_FactoryRejection_Wrapped(t *testing.T) {
	t.Parallel()
	// Invalid outcome string lands in calllog.New as ErrInvalid (the
	// catalogue check). Handler must wrap that into "crm log_call:
	// factory: ..." rather than propagating raw — verifies the factory
	// error-wrap branch.
	leads := newFakeLeads()
	calls := newFakeCallLogs()
	id := seedLead(t, leads)
	h := command.NewLogCallHandler(leads, calls, crmleadtest.InlineTenantUoW{}, fixedTime, newTestCallID)
	_, err := h.Handle(t.Context(), command.LogCallCommand{
		TenantID: testTenantID, LeadID: id,
		Outcome:              calllog.Outcome("not-in-catalogue"),
		LoggedByMembershipID: "01923400-0000-7000-8000-cccccccc0004",
	})
	if err == nil {
		t.Fatal("want factory error, got nil")
	}
	if !errors.Is(err, calllog.ErrInvalid) {
		t.Fatalf("want calllog.ErrInvalid wrapped, got %v", err)
	}
}

const (
	memberA = "01923400-0000-7000-8000-cccccccc00a1"
	memberB = "01923400-0000-7000-8000-cccccccc00b2"
)

// racingLeads models a reassignment that commits between a caller's scope
// check and its write: UpdateByID first reassigns the lead (as another
// transaction would have), then runs the guard. A handler that decided the
// scope BEFORE the transaction (via GetByID) does not see it.
type racingLeads struct {
	*crmleadtest.FakeRepository
	reassignTo      string
	getByIDCalls    int
	updateByIDCalls int
}

func (r *racingLeads) GetByID(ctx context.Context, tid tenancy.ID, id crmlead.ID) (*crmlead.CrmLead, error) {
	r.getByIDCalls++
	return r.FakeRepository.GetByID(ctx, tid, id)
}

func (r *racingLeads) UpdateByID(ctx context.Context, tid tenancy.ID, id crmlead.ID, fn func(*crmlead.CrmLead) (bool, error)) error {
	r.updateByIDCalls++
	return r.FakeRepository.UpdateByID(ctx, tid, id, func(l *crmlead.CrmLead) (bool, error) {
		if r.reassignTo != "" {
			if err := l.Assign(r.reassignTo, memberB, "raced", fixedTime()); err != nil {
				return false, err
			}
		}
		return fn(l)
	})
}

func assignedLead(t *testing.T, leads *crmleadtest.FakeRepository, to string) crmlead.ID {
	t.Helper()
	id := seedLead(t, leads)
	if err := leads.UpdateByID(t.Context(), testTenantID, id, func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Assign(to, memberB, "seed", fixedTime())
	}); err != nil {
		t.Fatalf("assign: %v", err)
	}
	return id
}

func TestLogCall_ScopeIsCheckedInsideTheTransaction(t *testing.T) {
	t.Parallel()
	fake := newFakeLeads()
	id := assignedLead(t, fake, memberA)
	leads := &racingLeads{FakeRepository: fake, reassignTo: memberB}
	calls := newFakeCallLogs()
	h := command.NewLogCallHandler(leads, calls, crmleadtest.InlineTenantUoW{}, fixedTime, newTestCallID)

	_, err := h.Handle(t.Context(), command.LogCallCommand{
		TenantID: testTenantID, LeadID: id, Outcome: calllog.OutcomeInterested,
		LoggedByMembershipID: memberA, OnlyAssignedTo: []string{memberA},
	})
	if !errors.Is(err, command.ErrLeadNotFound) {
		t.Fatalf("a lead reassigned before the write must not exist for its old assignee, got %v", err)
	}
	if rows := calls.ForLead(testTenantID, id); len(rows) != 0 {
		t.Fatalf("a call was logged on a lead outside the caller's scope: %d rows", len(rows))
	}
	if leads.getByIDCalls != 0 || leads.updateByIDCalls != 1 {
		t.Fatalf("scope must be decided by the locking UpdateByID inside the transaction: GetByID=%d UpdateByID=%d", leads.getByIDCalls, leads.updateByIDCalls)
	}
}

func TestCreateReminder_ScopeIsCheckedInsideTheTransaction(t *testing.T) {
	t.Parallel()
	fake := newFakeLeads()
	id := assignedLead(t, fake, memberA)
	leads := &racingLeads{FakeRepository: fake, reassignTo: memberB}
	reminders := newFakeReminders()
	h := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)

	_, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: id, Type: reminder.TypeManual,
		AssignedToMembershipID: memberA, CreatedByMembershipID: memberA,
		DueAt: fixedTime().Add(3600e9), OnlyAssignedTo: []string{memberA},
	})
	if !errors.Is(err, command.ErrLeadNotFound) {
		t.Fatalf("a lead reassigned before the write must not exist for its old assignee, got %v", err)
	}
	if leads.getByIDCalls != 0 || leads.updateByIDCalls != 1 {
		t.Fatalf("scope must be decided by the locking UpdateByID inside the transaction: GetByID=%d UpdateByID=%d", leads.getByIDCalls, leads.updateByIDCalls)
	}
}

// A team scope names several assignees (ADR 0075): a lead assigned to any of them is in
// scope, one assigned to anyone else is not, and a nil scope is unrestricted.
func TestLogCall_ScopeNamesSeveralAssignees(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		scope   []string
		allowed bool
	}{
		"a team that includes the assignee": {[]string{memberA, memberB}, true},
		"a team that excludes the assignee": {[]string{memberA}, false},
		"unrestricted":                      {nil, true},
	} {
		fake := newFakeLeads()
		id := assignedLead(t, fake, memberB)
		h := command.NewLogCallHandler(fake, newFakeCallLogs(), crmleadtest.InlineTenantUoW{}, fixedTime, newTestCallID)
		_, err := h.Handle(t.Context(), command.LogCallCommand{
			TenantID: testTenantID, LeadID: id, Outcome: calllog.OutcomeInterested,
			LoggedByMembershipID: memberA, OnlyAssignedTo: tc.scope,
		})
		if tc.allowed && err != nil {
			t.Errorf("%s: %v, want the call logged", name, err)
		}
		if !tc.allowed && !errors.Is(err, command.ErrLeadNotFound) {
			t.Errorf("%s: %v, want ErrLeadNotFound", name, err)
		}
	}
}
