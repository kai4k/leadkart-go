package subscribers_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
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

func newImportedSub(repo *notificationtest.FakeRepository) *subscribers.MembersImportedSubscriber {
	create := command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow }, func() notification.ID { return notification.ID(ids.NewV7().String()) })
	return subscribers.NewMembersImportedSubscriber(create, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func noticesFor(t *testing.T, repo *notificationtest.FakeRepository, tid, who uuid.UUID) []*notification.Notification {
	t.Helper()
	page, err := repo.ListPageForRecipient(t.Context(), tenant.ID(tid.String()), membership.ID(who.String()), notification.ListFilter{}, pagination.Cursor{}, 50)
	require.NoError(t, err)
	return page.Items
}

// One summary per existing manager and chunk (never one per record): the count in the words, the chunk
// as the source id, the actor as author; a redelivery of the event changes nothing.
func TestMembersImportedSubscriber_OneNoticePerManager(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newImportedSub(repo)
	tid, m1, m2, actor, chunk := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	evt := &identityevents.MembersImportedV1{
		ChunkFacts:     bulkimport.ChunkFacts{ChunkID: chunk, ActorMembershipID: actor},
		TenantIDClaim:  tid,
		ManagerReports: []identityevents.ManagerReportCount{{ManagerMembershipID: m1, Count: 2}, {ManagerMembershipID: m2, Count: 1}},
	}
	for range 2 {
		require.NoError(t, sub.Handle(t.Context(), evt))
	}
	two, one := noticesFor(t, repo, tid, m1), noticesFor(t, repo, tid, m2)
	require.Len(t, two, 1)
	require.Len(t, one, 1)
	require.Equal(t, "New people in your team", two[0].Title())
	require.Equal(t, "2 people were imported to report to you. They can sign in once an admin activates them.", two[0].Body())
	require.Equal(t, "1 person was imported to report to you. They can sign in once an admin activates them.", one[0].Body())
	require.Equal(t, notification.CategoryMembersImported, two[0].Category())
	require.Equal(t, chunk.String(), two[0].SourceEntityID())
	require.Equal(t, subscribers.SourceMembersImported, two[0].SourceEntityType())
	require.Equal(t, "/settings/users", two[0].DeepLink())
	require.Equal(t, membership.ID(actor.String()), two[0].CreatedByMembershipID())
	require.Empty(t, noticesFor(t, repo, tid, actor), "the importer is not told")
}

func TestMembersImportedSubscriber_NoManagersNoNotices(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newImportedSub(repo)
	require.NoError(t, sub.Handle(t.Context(), &identityevents.MembersImportedV1{TenantIDClaim: uuid.New()}))
}

// ADR 0076: staff import inside operator scope; the notice carries no author and never the operator.
func TestMembersImportedSubscriber_StaffImportHasNoAuthor(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newImportedSub(repo)
	tid, m := uuid.New(), uuid.New()
	require.NoError(t, sub.Handle(t.Context(), &identityevents.MembersImportedV1{
		ChunkFacts:     bulkimport.ChunkFacts{ChunkID: uuid.New(), OperatorPersonID: uuid.New()},
		TenantIDClaim:  tid,
		ManagerReports: []identityevents.ManagerReportCount{{ManagerMembershipID: m, Count: 3}},
	}))
	got := noticesFor(t, repo, tid, m)
	require.Len(t, got, 1)
	require.Empty(t, got[0].CreatedByMembershipID())
}
