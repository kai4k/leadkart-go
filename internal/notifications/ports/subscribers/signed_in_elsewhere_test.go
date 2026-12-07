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
}

func (f *fixedElsewhere) SignedInElsewhere(_ context.Context, personID uuid.UUID, in tenant.ID) (command.SignedInElsewhere, error) {
	f.person, f.in = personID, in
	return f.answer, nil
}

func newElsewhereSub(repo *notificationtest.FakeRepository, r command.SignedInElsewhereResolver) *subscribers.SignedInElsewhereSubscriber {
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewSignedInElsewhereSubscriber(create, r, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// Owner decision 4 (2026-12-08): each other company that still has the person tells its members who
// may mark them as left (and their manager) that they signed in to another company, never which;
// the notice opens the member in Team. A redelivery of the same sign-in is one notice.
func TestSignedInElsewhereSubscriber_TellsEachOtherCompany(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	x, y, z := uuid.New(), uuid.New(), uuid.New()
	inY, inZ, adminY, managerY, adminZ := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	r := &fixedElsewhere{answer: command.SignedInElsewhere{Name: "Asha Rao", Companies: []command.ElsewhereCompany{
		{TenantID: tenant.ID(y.String()), MembershipID: membership.ID(inY.String()), Tell: []membership.ID{membership.ID(adminY.String()), membership.ID(managerY.String())}},
		{TenantID: tenant.ID(z.String()), MembershipID: membership.ID(inZ.String()), Tell: []membership.ID{membership.ID(adminZ.String())}},
	}}}
	sub := newElsewhereSub(repo, r)
	person, session := uuid.New(), uuid.New()
	evt := &identityevents.PersonSessionStartedV1{PersonID: person, SessionID: session, SessionTenantID: x, SessionMembershipID: uuid.New()}
	for range 2 {
		require.NoError(t, sub.Handle(t.Context(), evt))
	}
	require.Equal(t, person, r.person)
	require.Equal(t, tenant.ID(x.String()), r.in)

	for _, c := range []struct{ tid, who, member uuid.UUID }{{y, adminY, inY}, {y, managerY, inY}, {z, adminZ, inZ}} {
		got := noticesFor(t, repo, c.tid, c.who)
		require.Len(t, got, 1)
		n := got[0]
		require.Equal(t, notification.CategoryMemberSignedInElsewhere, n.Category())
		require.Equal(t, "Asha Rao signed in to another company. If they have left, mark them as left.", n.Body())
		require.NotContains(t, n.Title()+n.Body(), x.String())
		require.Equal(t, subscribers.SourceMemberSignedInElsewhere, n.SourceEntityType())
		require.Equal(t, c.member.String()+":"+session.String(), n.SourceEntityID())
		require.Equal(t, "/settings/users", n.DeepLink())
		target, ok := n.Target()
		require.True(t, ok)
		require.Equal(t, notification.Target{Kind: notification.TargetTeamMember, ID: c.member.String()}, target)
	}
	require.Empty(t, noticesFor(t, repo, x, person), "the company signed in to is not told")
}

// A person current nowhere else tells nobody; a nameless person is "A member".
func TestSignedInElsewhereSubscriber_NobodyElsewhereAndNoName(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newElsewhereSub(repo, &fixedElsewhere{})
	require.NoError(t, sub.Handle(t.Context(), &identityevents.PersonSessionStartedV1{PersonID: uuid.New(), SessionID: uuid.New(), SessionTenantID: uuid.New()}))

	y, inY, admin := uuid.New(), uuid.New(), uuid.New()
	sub = newElsewhereSub(repo, &fixedElsewhere{answer: command.SignedInElsewhere{Companies: []command.ElsewhereCompany{
		{TenantID: tenant.ID(y.String()), MembershipID: membership.ID(inY.String()), Tell: []membership.ID{membership.ID(admin.String())}},
	}}})
	require.NoError(t, sub.Handle(t.Context(), &identityevents.PersonSessionStartedV1{PersonID: uuid.New(), SessionID: uuid.New(), SessionTenantID: uuid.New()}))
	got := noticesFor(t, repo, y, admin)
	require.Len(t, got, 1)
	require.True(t, strings.HasPrefix(got[0].Body(), "A member signed in to another company."), got[0].Body())
}
