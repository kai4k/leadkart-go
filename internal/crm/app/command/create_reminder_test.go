package command_test

import (
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const (
	testReminderAssignee = "01923400-0000-7000-8000-bbbbbbbb0001"
	testReminderCreator  = "01923400-0000-7000-8000-bbbbbbbb0002"
	testCallLogID        = "01923400-0000-7000-8000-bbbbbbbb0003"
)

func dueAt() time.Time {
	return time.Date(2026, 6, 3, 14, 0, 0, 0, time.UTC)
}

// ----- Manual reminder ------------------------------------------------------

func TestCreateReminder_ManualHappyPath(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	leadID := seedLead(t, leads)
	h := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	out, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: leadID,
		AssignedToMembershipID: testReminderAssignee,
		CreatedByMembershipID:  testReminderCreator,
		Type:                   reminder.TypeManual,
		DueAt:                  dueAt(),
		Notes:                  "ping in a day",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if out.ReminderID.IsZero() {
		t.Fatal("ReminderID should be set")
	}
	if out.AlreadyExisted {
		t.Fatal("AlreadyExisted should be false on happy path")
	}
}

func TestCreateReminder_LeadNotFound(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	h := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	_, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: crmlead.ID("01923400-0000-7000-8000-dddddddd0001"),
		AssignedToMembershipID: testReminderAssignee,
		CreatedByMembershipID:  testReminderCreator,
		Type:                   reminder.TypeManual,
		DueAt:                  dueAt(),
	})
	if !errors.Is(err, command.ErrLeadNotFound) {
		t.Fatalf("want ErrLeadNotFound, got %v", err)
	}
}

func TestCreateReminder_ManualRequiresCreator(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	leadID := seedLead(t, leads)
	h := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	_, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: leadID,
		AssignedToMembershipID: testReminderAssignee,
		Type:                   reminder.TypeManual,
		DueAt:                  dueAt(),
		// no CreatedByMembershipID
	})
	if err == nil || !errors.Is(err, reminder.ErrInvalid) {
		t.Fatalf("want reminder.ErrInvalid wrapped, got %v", err)
	}
}

// ----- Callback reminder ----------------------------------------------------

func TestCreateReminder_CallbackHappyPath(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	leadID := seedLead(t, leads)
	h := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	out, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: leadID,
		AssignedToMembershipID: testReminderAssignee,
		SourceCallLogID:        testCallLogID,
		Type:                   reminder.TypeCallback,
		DueAt:                  dueAt(),
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if out.ReminderID.IsZero() {
		t.Fatal("ReminderID should be set")
	}
}

func TestCreateReminder_CallbackDuplicateIsAcked(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	leadID := seedLead(t, leads)
	h := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	cmd := command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: leadID,
		AssignedToMembershipID: testReminderAssignee,
		SourceCallLogID:        testCallLogID,
		Type:                   reminder.TypeCallback,
		DueAt:                  dueAt(),
	}
	if _, err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("first Handle: %v", err)
	}
	out, err := h.Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("second Handle: %v", err)
	}
	if !out.AlreadyExisted {
		t.Fatal("AlreadyExisted should be true on duplicate")
	}
}

// ----- Mature-lead reminder -------------------------------------------------

func TestCreateReminder_MatureLeadHappyPath(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	leadID := seedLead(t, leads)
	h := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	out, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: leadID,
		AssignedToMembershipID: testReminderAssignee,
		Type:                   reminder.TypeMatureLead,
		DueAt:                  dueAt(),
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if out.ReminderID.IsZero() {
		t.Fatal("ReminderID should be set")
	}
}

func TestCreateReminder_MatureLeadDuplicateIsAcked(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	leadID := seedLead(t, leads)
	h := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	cmd := command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: leadID,
		AssignedToMembershipID: testReminderAssignee,
		Type:                   reminder.TypeMatureLead,
		DueAt:                  dueAt(),
	}
	if _, err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatalf("first Handle: %v", err)
	}
	out, err := h.Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("second Handle: %v", err)
	}
	if !out.AlreadyExisted {
		t.Fatal("AlreadyExisted should be true on duplicate")
	}
}

// ----- Input validation -----------------------------------------------------

func TestCreateReminder_RejectsZeroTenantID(t *testing.T) {
	t.Parallel()
	h := command.NewCreateReminderHandler(newFakeLeads(), newFakeReminders(), crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	_, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: tenant.ID(""), LeadID: crmlead.ID("01923400-0000-7000-8000-bbbbbbbb0010"),
		AssignedToMembershipID: testReminderAssignee, Type: reminder.TypeManual, DueAt: dueAt(),
	})
	if err == nil {
		t.Fatal("want input-validation error on zero TenantID")
	}
}

func TestCreateReminder_RejectsZeroLeadID(t *testing.T) {
	t.Parallel()
	h := command.NewCreateReminderHandler(newFakeLeads(), newFakeReminders(), crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	_, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: crmlead.ID(""),
		AssignedToMembershipID: testReminderAssignee, Type: reminder.TypeManual, DueAt: dueAt(),
	})
	if err == nil {
		t.Fatal("want input-validation error on zero LeadID")
	}
}

func TestCreateReminder_RejectsInvalidType(t *testing.T) {
	t.Parallel()
	h := command.NewCreateReminderHandler(newFakeLeads(), newFakeReminders(), crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	_, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: crmlead.ID("01923400-0000-7000-8000-bbbbbbbb0010"),
		AssignedToMembershipID: testReminderAssignee, Type: reminder.Type("invented"), DueAt: dueAt(),
	})
	if err == nil {
		t.Fatal("want input-validation error on invalid Type")
	}
}

func TestCreateReminder_RejectsZeroDueAt(t *testing.T) {
	t.Parallel()
	h := command.NewCreateReminderHandler(newFakeLeads(), newFakeReminders(), crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	_, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: crmlead.ID("01923400-0000-7000-8000-bbbbbbbb0010"),
		AssignedToMembershipID: testReminderAssignee, Type: reminder.TypeManual, DueAt: time.Time{},
	})
	if err == nil {
		t.Fatal("want input-validation error on zero DueAt")
	}
}

// ----- A lost lead takes no reminder (fix wave 2, F3) -------------------------

// seedLeadAt seeds a lead and moves it to the stage: lost, or converted.
func seedLeadAt(t *testing.T, leads *crmleadtest.FakeRepository, stage crmlead.Stage) crmlead.ID {
	t.Helper()
	id := seedLead(t, leads)
	if err := leads.UpdateByID(t.Context(), testTenantID, id, func(l *crmlead.CrmLead) (bool, error) {
		switch stage {
		case crmlead.StageLost:
			return true, l.Lose("01923400-0000-7000-8000-cccccccc000a", "gone", fixedSeed)
		case crmlead.StageConverted:
			return true, l.Convert("01923400-0000-7000-8000-cccccccc000a", fixedSeed)
		}
		return false, fmt.Errorf("seedLeadAt: stage %s", stage)
	}); err != nil {
		t.Fatalf("seed stage %s: %v", stage, err)
	}
	return id
}

func TestCreateReminder_ALostLeadTakesNoReminderOfAnyType(t *testing.T) {
	t.Parallel()
	for name, cmd := range map[string]command.CreateReminderCommand{
		"manual":      {Type: reminder.TypeManual, CreatedByMembershipID: testReminderCreator},
		"callback":    {Type: reminder.TypeCallback, SourceCallLogID: testCallLogID},
		"mature_lead": {Type: reminder.TypeMatureLead},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leads := newFakeLeads()
			reminders := newFakeReminders()
			cmd.TenantID, cmd.LeadID = testTenantID, seedLeadAt(t, leads, crmlead.StageLost)
			cmd.AssignedToMembershipID, cmd.DueAt = testReminderAssignee, dueAt()
			h := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
			_, err := h.Handle(t.Context(), cmd)
			if !errors.Is(err, command.ErrLeadTerminal) {
				t.Fatalf("want ErrLeadTerminal, got %v", err)
			}
			if len(reminders.ByID) != 0 {
				t.Fatalf("a lost lead got %d reminders", len(reminders.ByID))
			}
		})
	}
}

func TestCreateReminder_AConvertedLeadStillTakesOne(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	id := seedLeadAt(t, leads, crmlead.StageConverted)
	h := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	if _, err := h.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: id, AssignedToMembershipID: testReminderAssignee,
		CreatedByMembershipID: testReminderCreator, Type: reminder.TypeManual, DueAt: dueAt(),
	}); err != nil {
		t.Fatalf("converted lead: %v", err)
	}
	if len(reminders.ByID) != 1 {
		t.Fatalf("want one reminder, got %d", len(reminders.ByID))
	}
}
