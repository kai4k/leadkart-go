package subscribers_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// A lost lead's follow-ups end: its pending reminders are cancelled with the reason, the member who lost it named, and a
// second delivery of the event changes nothing.
func TestLeadLost_CancelsThePendingRemindersOnceWhateverIsDeliveredTwice(t *testing.T) {
	t.Parallel()
	repo := remindertest.NewFakeRepository()
	tid, lead, by := tenant.ID(uuid.NewString()), crmlead.ID(uuid.NewString()), uuid.New()
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	r, err := reminder.NewManualReminder(reminder.ID(uuid.NewString()), tid, lead, uuid.NewString(), uuid.NewString(), now.Add(time.Hour), "call", now)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), r))

	sub := subscribers.NewLeadLostSubscriber(command.NewCancelLostLeadRemindersHandler(repo, func() time.Time { return now }))
	evt := &integrationevents.CrmLeadLostV1{TenantIDClaim: uuid.MustParse(tid.String()), LeadID: uuid.MustParse(lead.String()), LostByMembershipID: by, OccurredAtUTC: now}
	for range 2 {
		require.NoError(t, sub.Handle(t.Context(), evt))
	}
	got, err := repo.GetByID(t.Context(), tid, r.ID())
	require.NoError(t, err)
	require.Equal(t, reminder.StateCancelled, got.State())
	require.Equal(t, by.String(), got.CancelledByMembershipID())
	require.Equal(t, command.LostLeadReminderReason, got.CancelReason())
}
