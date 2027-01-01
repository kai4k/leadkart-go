package subscribers_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

type fixedSavedSearches []command.SavedSearchMatch

func (f fixedSavedSearches) SavedSearchMatches(context.Context, string) ([]command.SavedSearchMatch, error) {
	return f, nil
}

// A member is told once per new lead, also when two of their searches match it or the event is redelivered.
func TestSavedSearchAlerts_OneNoticePerMemberAndLead(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	m := memberid.ID(ids.NewV7().String())
	lead := uuid.NewString()
	sub := subscribers.NewSavedSearchAlertSubscriber(newCreate(repo, func() time.Time { return alertNow }), fixedSavedSearches{
		{TenantID: tenancy.ID(tid.String()), Member: m, Search: "Surat tablets"},
		{TenantID: tenancy.ID(tid.String()), Member: m, Search: "Gujarat"},
	})
	evt := &platformevents.LeadVerifiedV1{PlatformLeadID: lead}

	require.NoError(t, sub.HandleLeadVerified(t.Context(), evt))
	require.NoError(t, sub.HandleLeadVerified(t.Context(), evt))

	items := inbox(t, repo, tid, m)
	require.Len(t, items, 1)
	require.Equal(t, notification.CategoryNewLead, items[0].Category())
	require.Contains(t, items[0].Body(), "Surat tablets")
	target, ok := items[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetMarketplaceLead, ID: lead}, target)
}
