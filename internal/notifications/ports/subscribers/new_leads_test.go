package subscribers_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

type fixedLeadAssigners []memberid.ID

func (f fixedLeadAssigners) LeadAssigners(context.Context, tenancy.ID) ([]memberid.ID, error) {
	return f, nil
}

func TestNewLeads_APurchasedLeadIsToldToThoseWhoAssignLeadsOnce(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid, lead := uuid.New(), uuid.New()
	m := memberid.ID(ids.NewV7().String())
	sub := subscribers.NewNewLeadsSubscriber(newCreate(repo, func() time.Time { return alertNow }), fixedLeadAssigners{m}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	evt := &crmevents.LeadsRegisteredV1{TenantIDClaim: tid, Source: "purchased", Items: []crmevents.RegisteredLead{{LeadID: lead}}}

	require.NoError(t, sub.HandleLeadsRegistered(t.Context(), evt))
	require.NoError(t, sub.HandleLeadsRegistered(t.Context(), evt))

	items := inbox(t, repo, tid, m)
	require.Len(t, items, 1)
	require.Equal(t, notification.CategoryNewLead, items[0].Category())
	target, ok := items[0].Target()
	require.True(t, ok)
	require.Equal(t, notification.Target{Kind: notification.TargetLead, ID: lead.String()}, target)
}

// A lead typed in or imported is not news to the company that wrote it.
func TestNewLeads_ALeadTheCompanyEnteredItselfTellsNobody(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid := uuid.New()
	m := memberid.ID(ids.NewV7().String())
	sub := subscribers.NewNewLeadsSubscriber(newCreate(repo, func() time.Time { return alertNow }), fixedLeadAssigners{m}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	for _, source := range []string{"manual", "import"} {
		require.NoError(t, sub.HandleLeadsRegistered(t.Context(), &crmevents.LeadsRegisteredV1{
			TenantIDClaim: tid, Source: source, Items: []crmevents.RegisteredLead{{LeadID: uuid.New()}},
		}))
	}
	require.Empty(t, inbox(t, repo, tid, m))
}
