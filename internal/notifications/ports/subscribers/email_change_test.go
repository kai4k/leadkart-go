package subscribers_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

var emailChangeAt = time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)

func newEmailChangeSub(t *testing.T) (*subscribers.EmailChangeSubscriber, *notificationtest.FakeRepository) {
	t.Helper()
	repo := notificationtest.NewFakeRepository()
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return emailChangeAt }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewEmailChangeSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil))), repo
}

// ADR 0078: the member whose sign-in email changed is told in their inbox, once per change
// (a redelivery is the same notice), with the page the web opens; a change with no inbox
// named (nobody to tell) writes nothing.
func TestEmailChange_TellsTheMemberWhoseEmailChanged(t *testing.T) {
	t.Parallel()
	sub, repo := newEmailChangeSub(t)
	tid, member := uuid.New(), uuid.New()
	evt := &identityevents.PersonEmailChangedV1{
		PersonID: uuid.New(), OldEmail: "old@e.test", NewEmail: "new@e.test", ChangedBy: uuid.New(),
		NotifyTenantID: tid.String(), NotifyMembershipID: member.String(), OccurredAtUTC: emailChangeAt,
	}
	require.NoError(t, sub.HandleEmailChanged(t.Context(), evt))
	require.NoError(t, sub.HandleEmailChanged(t.Context(), evt)) // redelivered

	got := inbox(t, repo, tid, membership.ID(member.String()))
	require.Len(t, got, 1)
	require.Equal(t, notification.CategoryEmailChange, got[0].Category())
	require.Contains(t, got[0].Body(), "new@e.test")
	target, ok := got[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetAccount}, target)

	silent, silentRepo := newEmailChangeSub(t)
	require.NoError(t, silent.HandleEmailChanged(t.Context(), &identityevents.PersonEmailChangedV1{
		PersonID: uuid.New(), NewEmail: "x@e.test", OccurredAtUTC: emailChangeAt,
	}))
	require.Empty(t, silentRepo.Store)
}

// A denied request tells the requester, with the reason.
func TestEmailChange_TellsTheRequesterTheirRequestWasDenied(t *testing.T) {
	t.Parallel()
	sub, repo := newEmailChangeSub(t)
	tid, requester := uuid.New(), uuid.New()
	require.NoError(t, sub.HandleDenied(t.Context(), &identityevents.EmailChangeRequestDeniedV1{
		RequestID: uuid.New(), TenantIDClaim: tid, RequesterMembershipID: requester, PersonID: uuid.New(),
		DecidedByMembership: uuid.New(), Reason: "Use your work address", OccurredAtUTC: emailChangeAt,
	}))
	got := inbox(t, repo, tid, membership.ID(requester.String()))
	require.Len(t, got, 1)
	require.Equal(t, notification.CategoryEmailChange, got[0].Category())
	require.Contains(t, got[0].Body(), "Use your work address")
	target, ok := got[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.TargetAccount, target.Kind)
}
