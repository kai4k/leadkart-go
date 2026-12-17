package subscribers_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

// Staff two-step sign-in (production lane Task 15): a reset of the person's second factor and a
// recovery code used each tell the person in the inbox named by the event, once per fact (a
// redelivery is one notice); an event that names no inbox tells nobody.
func TestMfaNotices_ResetAndRecoveryCodeUsed(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	sub := subscribers.NewMfaNoticesSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
	tenantID, member, person := uuid.New(), uuid.New(), uuid.New()
	at := alertNow.Add(-time.Minute)
	reset := &identityevents.MfaResetV1{PersonID: person, FactorID: uuid.New(), ByPersonID: uuid.New(),
		NotifyTenantID: tenantID.String(), NotifyMembershipID: member.String(), OccurredAtUTC: at}
	used := &identityevents.MfaRecoveryCodeUsedV1{PersonID: person, FactorID: uuid.New(), CodesLeft: 9,
		NotifyTenantID: tenantID.String(), NotifyMembershipID: member.String(), OccurredAtUTC: at}
	for range 2 {
		require.NoError(t, sub.HandleReset(t.Context(), reset))
		require.NoError(t, sub.HandleRecoveryCodeUsed(t.Context(), used))
	}
	got := noticesFor(t, repo, tenantID, member)
	require.Len(t, got, 2)
	byType := map[string]*notification.Notification{}
	for _, n := range got {
		require.Equal(t, notification.CategoryAccountSecurity, n.Category())
		byType[n.SourceEntityType()] = n
	}
	require.Contains(t, byType[subscribers.SourceMfaReset].Body(), "reset")
	require.Contains(t, byType[subscribers.SourceMfaRecoveryCodeUsed].Body(), "9 recovery codes left")

	nobody := &identityevents.MfaResetV1{PersonID: person, FactorID: uuid.New(), ByPersonID: uuid.New(), OccurredAtUTC: at}
	require.NoError(t, sub.HandleReset(t.Context(), nobody))
	require.Len(t, noticesFor(t, repo, tenantID, member), 2)
}
