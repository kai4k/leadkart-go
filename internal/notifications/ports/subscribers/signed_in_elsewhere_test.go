package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

type fixedElsewhere struct {
	answer command.SignedInElsewhere
	person uuid.UUID
	in     tenant.ID
	member membership.ID
	calls  int
}

func (f *fixedElsewhere) SignedInElsewhere(_ context.Context, personID uuid.UUID, in tenant.ID, member membership.ID) (command.SignedInElsewhere, error) {
	f.person, f.in, f.member = personID, in, member
	f.calls++
	return f.answer, nil
}

func newElsewhereSub(repo *notificationtest.FakeRepository, r command.SignedInElsewhereResolver) *subscribers.SignedInElsewhereSubscriber {
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewSignedInElsewhereSubscriber(create, r, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// One device per login (ADR 0079 amendment fix round 1, I1): a sign-in that ended the same login's
// earlier session tells that company's members who may switch the member off or mark them as left
// (and their manager); the notice opens the member in Team, and a redelivery of the same sign-in is
// one notice. No other company is asked about or told.
func TestSignedInElsewhereSubscriber_TellsTheLoginsOwnCompany(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	x, inX, adminX, managerX := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	r := &fixedElsewhere{answer: command.SignedInElsewhere{Name: "Asha Rao", Tell: []membership.ID{membership.ID(adminX.String()), membership.ID(managerX.String())}}}
	sub := newElsewhereSub(repo, r)
	person, session := uuid.New(), uuid.New()
	evt := &identityevents.PersonSessionStartedV1{PersonID: person, SessionID: session, PreviousSessionID: uuid.New(), SessionTenantID: x, SessionMembershipID: inX}
	for range 2 {
		require.NoError(t, sub.Handle(t.Context(), evt))
	}
	require.Equal(t, person, r.person)
	require.Equal(t, tenant.ID(x.String()), r.in)
	require.Equal(t, membership.ID(inX.String()), r.member)

	for _, who := range []uuid.UUID{adminX, managerX} {
		got := noticesFor(t, repo, x, who)
		require.Len(t, got, 1)
		n := got[0]
		require.Equal(t, notification.CategoryMemberSignedInElsewhere, n.Category())
		require.Equal(t, "Signed in on another device", n.Title())
		require.Equal(t, "Asha Rao signed in on another device, and the earlier session ended.", n.Body())
		require.Equal(t, subscribers.SourceMemberSignedInElsewhere, n.SourceEntityType())
		require.Equal(t, inX.String()+":"+session.String(), n.SourceEntityID())
		require.Equal(t, "/settings/users", n.DeepLink())
		target, ok := n.Target()
		require.True(t, ok)
		require.Equal(t, notification.Target{Kind: notification.TargetTeamMember, ID: inX.String()}, target)
	}
}

// A login's first session ended nothing: nobody is asked or told. A nameless person is "A member".
func TestSignedInElsewhereSubscriber_AFirstSessionTellsNobodyAndNoName(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	x, admin := uuid.New(), uuid.New()
	r := &fixedElsewhere{answer: command.SignedInElsewhere{Tell: []membership.ID{membership.ID(admin.String())}}}
	sub := newElsewhereSub(repo, r)
	require.NoError(t, sub.Handle(t.Context(), &identityevents.PersonSessionStartedV1{PersonID: uuid.New(), SessionID: uuid.New(), SessionTenantID: x, SessionMembershipID: uuid.New()}))
	require.Zero(t, r.calls, "a first session must not resolve anyone")
	require.Empty(t, noticesFor(t, repo, x, admin))

	require.NoError(t, sub.Handle(t.Context(), &identityevents.PersonSessionStartedV1{PersonID: uuid.New(), SessionID: uuid.New(), PreviousSessionID: uuid.New(), SessionTenantID: x, SessionMembershipID: uuid.New()}))
	got := noticesFor(t, repo, x, admin)
	require.Len(t, got, 1)
	require.True(t, strings.HasPrefix(got[0].Body(), "A member signed in on another device"), got[0].Body())
}
