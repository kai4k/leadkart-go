package subscribers_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

func newRegisteredSub(repo *notificationtest.FakeRepository) *subscribers.MembersRegisteredSubscriber {
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewMembersRegisteredSubscriber(create)
}

func noticesFor(t *testing.T, repo *notificationtest.FakeRepository, tid, who uuid.UUID) []*notification.Notification {
	t.Helper()
	page, err := repo.ListPageForRecipient(t.Context(), tenant.ID(tid.String()), membership.ID(who.String()), notification.ListFilter{}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	return page.Items
}

func item(manager uuid.UUID, active bool) identityevents.MemberRegisteredItem {
	return identityevents.MemberRegisteredItem{MembershipID: uuid.New(), PersonID: uuid.New(), ReportsTo: manager, ReportsToActive: active}
}

// One summary per Active manager and event (never one per person): the count in the words, a redelivery
// of the event changes nothing, and nobody else is told.
func TestMembersRegistered_OneNoticePerActiveManager(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newRegisteredSub(repo)
	tid, m1, m2, inactive := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	evt := &identityevents.MembersRegisteredV1{
		TenantIDClaim: tid, Source: "import", ImportID: uuid.New(),
		Items: []identityevents.MemberRegisteredItem{item(m1, true), item(m1, true), item(m2, true), item(inactive, false), item(uuid.Nil, false)},
	}
	require.NoError(t, sub.Handle(t.Context(), evt))

	two, one := noticesFor(t, repo, tid, m1), noticesFor(t, repo, tid, m2)
	require.Len(t, two, 1)
	require.Len(t, one, 1)
	require.Equal(t, "New people in your team", two[0].Title())
	require.Equal(t, "2 people were imported to report to you. They can sign in once an admin activates them.", two[0].Body())
	require.Equal(t, "1 person was imported to report to you. They can sign in once an admin activates them.", one[0].Body())
	require.Equal(t, notification.CategoryMembersAdded, two[0].Category())
	require.Equal(t, subscribers.SourceMembersAdded, two[0].SourceEntityType())
	require.Equal(t, "/settings/users", two[0].DeepLink())
	require.Empty(t, two[0].CreatedByMembershipID(), "the event names no actor, so the notice claims no author")
	require.Empty(t, noticesFor(t, repo, tid, inactive), "a manager who was not Active at registration is not told")
}

// D4: a manual add tells the manager too, on the same event shape.
func TestMembersRegistered_ManualAddTellsTheManager(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newRegisteredSub(repo)
	tid, manager := uuid.New(), uuid.New()
	require.NoError(t, sub.Handle(t.Context(), &identityevents.MembersRegisteredV1{
		TenantIDClaim: tid, Source: "manual", Items: []identityevents.MemberRegisteredItem{item(manager, true)},
	}))
	got := noticesFor(t, repo, tid, manager)
	require.Len(t, got, 1)
	require.Equal(t, "1 person was added to report to you.", got[0].Body())
}

func TestMembersRegistered_NoManagerNoNotice(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newRegisteredSub(repo)
	tid := uuid.New()
	require.NoError(t, sub.Handle(t.Context(), &identityevents.MembersRegisteredV1{
		TenantIDClaim: tid, Source: "manual", Items: []identityevents.MemberRegisteredItem{item(uuid.Nil, false)},
	}))
	require.NoError(t, sub.Handle(t.Context(), &identityevents.MembersRegisteredV1{TenantIDClaim: tid, Source: "import"}))
	require.Empty(t, repo.Store)
}

// A redelivery changes nothing, and a second chunk of one import tells the manager again (its own
// members, its own notice).
func TestMembersRegistered_RedeliveryIsDeduped(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newRegisteredSub(repo)
	tid, manager, importID := uuid.New(), uuid.New(), uuid.New()
	first := &identityevents.MembersRegisteredV1{TenantIDClaim: tid, Source: "import", ImportID: importID, Items: []identityevents.MemberRegisteredItem{item(manager, true)}}
	second := &identityevents.MembersRegisteredV1{TenantIDClaim: tid, Source: "import", ImportID: importID, Items: []identityevents.MemberRegisteredItem{item(manager, true)}}
	for range 3 {
		require.NoError(t, sub.Handle(t.Context(), first))
	}
	require.Len(t, noticesFor(t, repo, tid, manager), 1)
	require.NoError(t, sub.Handle(t.Context(), second))
	require.Len(t, noticesFor(t, repo, tid, manager), 2)
}

// ADR 0083: the import body stays word for word, with its activation line (imported members are created
// Inactive); a manual add is worded neutrally with none (the member is Active). The event carries no
// per-member status, so the source is what the words follow, singular and plural alike.
func TestMembersRegistered_BodyFollowsTheSource(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source string
		n      int
		want   string
	}{
		{"import", 1, "1 person was imported to report to you. They can sign in once an admin activates them."},
		{"import", 3, "3 people were imported to report to you. They can sign in once an admin activates them."},
		{"manual", 1, "1 person was added to report to you."},
		{"manual", 3, "3 people were added to report to you."},
	} {
		t.Run(tc.source, func(t *testing.T) {
			t.Parallel()
			repo := notificationtest.NewFakeRepository()
			sub := newRegisteredSub(repo)
			tid, manager := uuid.New(), uuid.New()
			items := make([]identityevents.MemberRegisteredItem, tc.n)
			for i := range items {
				items[i] = item(manager, true)
			}
			require.NoError(t, sub.Handle(t.Context(), &identityevents.MembersRegisteredV1{TenantIDClaim: tid, Source: tc.source, Items: items}))
			got := noticesFor(t, repo, tid, manager)
			require.Len(t, got, 1)
			require.Equal(t, tc.want, got[0].Body())
		})
	}
}

// M-2: a manager who added their own report is not told of it, on either path (owner decision D4); the
// other managers of the same event still are, and so is a manager when someone else added the report.
func TestMembersRegistered_ASelfAddingManagerIsNotTold(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"manual", "import"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			repo := notificationtest.NewFakeRepository()
			sub := newRegisteredSub(repo)
			tid, self, other := uuid.New(), uuid.New(), uuid.New()
			require.NoError(t, sub.Handle(t.Context(), &identityevents.MembersRegisteredV1{
				TenantIDClaim: tid, Source: source, CreatedByMembershipID: self,
				Items: []identityevents.MemberRegisteredItem{item(self, true), item(other, true)},
			}))
			require.Empty(t, noticesFor(t, repo, tid, self), "the actor is the manager: nothing to tell")
			require.Len(t, noticesFor(t, repo, tid, other), 1, "another manager of the event is told")

			require.NoError(t, sub.Handle(t.Context(), &identityevents.MembersRegisteredV1{
				TenantIDClaim: tid, Source: source, CreatedByMembershipID: other,
				Items: []identityevents.MemberRegisteredItem{item(self, true)},
			}))
			require.Len(t, noticesFor(t, repo, tid, self), 1, "someone else added the report: the manager is told")
		})
	}
}
