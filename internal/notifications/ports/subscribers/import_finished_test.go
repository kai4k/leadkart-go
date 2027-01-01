package subscribers_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

func TestImportFinished_TellsTheMemberWhoRanItOnce(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid, imp, member := uuid.New(), uuid.New(), uuid.New()
	sub := subscribers.NewImportFinishedSubscriber(newCreate(repo, func() time.Time { return alertNow }))
	evt := &importsevents.ImportFinishedV1{TenantIDClaim: tid, ImportID: imp, Kind: "suppliers", FileName: "vendors.csv", ActorMembershipID: member}

	require.NoError(t, sub.HandleImportFinished(t.Context(), evt))
	require.NoError(t, sub.HandleImportFinished(t.Context(), evt))

	items := inbox(t, repo, tid, memberid.ID(member.String()))
	require.Len(t, items, 1)
	require.Equal(t, notification.CategoryImportDone, items[0].Category())
	require.Contains(t, items[0].Body(), "vendors.csv")
	target, ok := items[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetImport, ID: imp.String()}, target)
}

// LeadKart staff ran it: there is no member to tell.
func TestImportFinished_AnOperatorsImportTellsNobody(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := subscribers.NewImportFinishedSubscriber(newCreate(repo, func() time.Time { return alertNow }))
	require.NoError(t, sub.HandleImportFinished(t.Context(), &importsevents.ImportFinishedV1{
		TenantIDClaim: uuid.New(), ImportID: uuid.New(), Kind: "leads", FileName: "a.csv",
	}))
}
