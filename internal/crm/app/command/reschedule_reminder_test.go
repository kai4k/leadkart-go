package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

func seedPendingReminder(t *testing.T) (command.RescheduleReminderHandler, *crmleadtest.FakeRepository, reminder.Repository, reminder.ID) {
	t.Helper()
	leads := newFakeLeads()
	reminders := newFakeReminders()
	leadID := seedLead(t, leads)
	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	out, err := create.Handle(t.Context(), command.CreateReminderCommand{
		TenantID: testTenantID, LeadID: leadID, AssignedToMembershipID: testReminderAssignee,
		CreatedByMembershipID: testReminderCreator, Type: reminder.TypeManual, DueAt: dueAt(), Notes: "call back",
	})
	require.NoError(t, err)
	return command.NewRescheduleReminderHandler(reminders, leads, fixedTime), leads, reminders, out.ReminderID
}

func TestRescheduleReminder_MovesItAndKeepsTheNote(t *testing.T) {
	t.Parallel()
	h, _, reminders, id := seedPendingReminder(t)
	to := fixedTime().Add(5 * 24 * time.Hour)
	require.NoError(t, h.Handle(t.Context(), command.RescheduleReminderCommand{
		TenantID: testTenantID, ReminderID: id, RescheduledByMembershipID: testReminderCreator, DueAt: to,
	}))
	got, err := reminders.GetByID(t.Context(), testTenantID, id)
	require.NoError(t, err)
	require.True(t, got.DueAt().Equal(to))
	require.Equal(t, "call back", got.Notes())
}

func TestRescheduleReminder_RefusesThePastAndTheDone(t *testing.T) {
	t.Parallel()
	h, _, reminders, id := seedPendingReminder(t)
	err := h.Handle(t.Context(), command.RescheduleReminderCommand{
		TenantID: testTenantID, ReminderID: id, RescheduledByMembershipID: testReminderCreator, DueAt: fixedTime().Add(-time.Hour),
	})
	require.ErrorIs(t, err, reminder.ErrDueInPast)

	require.NoError(t, command.NewCancelReminderHandler(reminders, newFakeLeads(), fixedTime).Handle(t.Context(), command.CancelReminderCommand{
		TenantID: testTenantID, ReminderID: id, CancelledByMembershipID: testReminderCreator, Reason: "not needed",
	}))
	err = h.Handle(t.Context(), command.RescheduleReminderCommand{
		TenantID: testTenantID, ReminderID: id, RescheduledByMembershipID: testReminderCreator, DueAt: fixedTime().Add(time.Hour),
	})
	require.ErrorIs(t, err, command.ErrReminderNotPending)
	require.NotErrorIs(t, err, command.ErrReminderTerminal)
}

func TestRescheduleReminder_OutsideTheCallersScopeIsNotFoundBeforeAnythingElse(t *testing.T) {
	t.Parallel()
	h, _, _, id := seedPendingReminder(t)
	// the past AND out of scope: the scope answers first (ADR 0075)
	err := h.Handle(t.Context(), command.RescheduleReminderCommand{
		TenantID: testTenantID, ReminderID: id, RescheduledByMembershipID: testReminderCreator, DueAt: fixedTime().Add(-time.Hour),
		OnlyAssignedTo: []string{"01923400-0000-7000-8000-cccccccc0099"},
	})
	require.ErrorIs(t, err, command.ErrReminderNotFound)
	err = h.Handle(t.Context(), command.RescheduleReminderCommand{
		TenantID: testTenantID, ReminderID: reminder.ID("01923400-0000-7000-8000-eeeeeeee0001"), RescheduledByMembershipID: testReminderCreator, DueAt: fixedTime().Add(time.Hour),
	})
	require.ErrorIs(t, err, command.ErrReminderNotFound)
}
