package command_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
)

// Losing a lead ends its follow-ups: every pending reminder is cancelled, with the reason, by the member who lost the
// lead; a reminder already sent stays as it is; another lead's are not touched; and running it again cancels nothing.
func TestCancelLostLeadReminders_EndsThePendingOnesOnceAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	leads, reminders := newFakeLeads(), newFakeReminders()
	lost, other := seedLead(t, leads), seedLead(t, leads)
	create := command.NewCreateReminderHandler(leads, reminders, crmleadtest.InlineTenantUoW{}, fixedTime, newTestReminderID)
	add := func(lead crmlead.ID, hours int) reminder.ID {
		out, err := create.Handle(t.Context(), command.CreateReminderCommand{
			TenantID: testTenantID, LeadID: lead, AssignedToMembershipID: testReminderAssignee,
			CreatedByMembershipID: testReminderCreator, Type: reminder.TypeManual, DueAt: fixedTime().Add(time.Duration(hours) * time.Hour),
		})
		require.NoError(t, err)
		return out.ReminderID
	}
	pendingA, pendingB, sent, elsewhere := add(lost, 1), add(lost, 2), add(lost, 3), add(other, 4)
	require.NoError(t, reminders.UpdateByID(t.Context(), testTenantID, sent, func(r *reminder.Reminder) (bool, error) {
		return true, r.MarkSent(testReminderCreator, fixedTime())
	}))

	h := command.NewCancelLostLeadRemindersHandler(reminders, fixedTime)
	n, err := h.Handle(t.Context(), command.CancelLostLeadRemindersCommand{TenantID: testTenantID, LeadID: lost, By: testReminderCreator})
	require.NoError(t, err)
	require.Equal(t, 2, n)
	for _, id := range []reminder.ID{pendingA, pendingB} {
		got, err := reminders.GetByID(t.Context(), testTenantID, id)
		require.NoError(t, err)
		require.Equal(t, reminder.StateCancelled, got.State(), "kept, never deleted")
		require.Equal(t, command.LostLeadReminderReason, got.CancelReason())
		require.Equal(t, testReminderCreator, got.CancelledByMembershipID())
	}
	for id, want := range map[reminder.ID]reminder.State{sent: reminder.StateSent, elsewhere: reminder.StatePending} {
		got, err := reminders.GetByID(t.Context(), testTenantID, id)
		require.NoError(t, err)
		require.Equal(t, want, got.State())
	}

	n, err = h.Handle(t.Context(), command.CancelLostLeadRemindersCommand{TenantID: testTenantID, LeadID: lost, By: testReminderCreator})
	require.NoError(t, err)
	require.Zero(t, n, "a second delivery cancels nothing")
}
