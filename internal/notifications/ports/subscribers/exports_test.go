package subscribers_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	exportsevents "github.com/leadkart/leadkart-go/internal/exports/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

func newExportSubscriber(repo *notificationtest.FakeRepository) *subscribers.ExportSubscriber {
	return subscribers.NewExportSubscriber(command.NewCreateNotificationHandler(repo, func() time.Time { return alertNow },
		func() notification.ID { return notification.ID(ids.NewV7().String()) }))
}

func requireExportNotice(t *testing.T, repo *notificationtest.FakeRepository, tenantID, member, exportID uuid.UUID, title string) {
	t.Helper()
	got := noticesFor(t, repo, tenantID, member)
	require.Len(t, got, 1)
	require.Equal(t, notification.CategoryExport, got[0].Category())
	require.Equal(t, title, got[0].Title())
	target, ok := got[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetExport, ID: exportID.String()}, target)
}

func TestExportReady_NotifiesTheRequesterOnce(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newExportSubscriber(repo)
	evt := &exportsevents.ExportReadyV1{TenantIDClaim: uuid.New(), ExportID: uuid.New(), MembershipID: uuid.New(), Name: "itc-04"}
	for range 2 {
		require.NoError(t, sub.HandleReady(t.Context(), evt))
	}
	requireExportNotice(t, repo, evt.TenantIDClaim, evt.MembershipID, evt.ExportID, "Your itc-04 export is ready")
}

func TestExportFailed_NotifiesTheRequester(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	sub := newExportSubscriber(repo)
	evt := &exportsevents.ExportFailedV1{TenantIDClaim: uuid.New(), ExportID: uuid.New(), MembershipID: uuid.New(), Name: "itc-04"}
	require.NoError(t, sub.HandleFailed(t.Context(), evt))
	requireExportNotice(t, repo, evt.TenantIDClaim, evt.MembershipID, evt.ExportID, "Your itc-04 export failed")
}
