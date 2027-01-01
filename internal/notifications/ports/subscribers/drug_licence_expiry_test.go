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
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
)

type fixedCompanyAdmins []memberid.ID

func (f fixedCompanyAdmins) CompanyAdmins(context.Context, tenancy.ID) ([]memberid.ID, error) {
	return f, nil
}

func TestDrugLicenceExpiry_EachStageIsToldOnce(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	tid, licence := uuid.New(), uuid.New()
	m := memberid.ID(ids.NewV7().String())
	sub := subscribers.NewDrugLicenceExpirySubscriber(newCreate(repo, func() time.Time { return alertNow }), fixedCompanyAdmins{m}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	soon := &identityevents.DrugLicenceExpiringV1{
		TenantIDClaim: tid, LicenceID: licence, Number: "MH-20B-1", ValidTo: time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC),
	}
	expired := *soon
	expired.Expired = true

	for _, evt := range []*identityevents.DrugLicenceExpiringV1{soon, soon, &expired, &expired} {
		require.NoError(t, sub.HandleDrugLicenceExpiring(t.Context(), evt))
	}

	items := inbox(t, repo, tid, m)
	require.Len(t, items, 2, "one before it lapses, one after")
	for _, n := range items {
		require.Equal(t, notification.CategoryLicenceExpiry, n.Category())
		require.Contains(t, n.Title(), "MH-20B-1")
		target, ok := n.Target()
		require.True(t, ok)
		require.Equal(t, notification.Target{Kind: notification.TargetCompanyLicences}, target)
	}
}
