package crmlead_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestParseSource(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"purchased", "manual", "imported"} {
		s, err := crmlead.ParseSource(ok)
		require.NoError(t, err)
		require.Equal(t, ok, s.String())
	}
	for _, bad := range []string{"", "Imported", "Manual"} {
		_, err := crmlead.ParseSource(bad)
		require.ErrorIs(t, err, crmlead.ErrInvalid, bad)
	}
}

func TestLeadSourceIsDerivedFromThePurchase(t *testing.T) {
	t.Parallel()
	tid := tenant.ID(ids.NewV7().String())
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

	hand, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid,
		crmlead.Profile{ContactName: "Hand Entered", PhoneE164: "+919876543210"}, ids.NewV7().String(), now)
	require.NoError(t, err)
	require.Equal(t, crmlead.SourceManual, hand.Source())

	bought, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, crmlead.PurchaseSnapshot{
		PurchaseID: ids.NewV7().String(), PlatformLeadID: ids.NewV7().String(),
		ContactName: "Bought", MobileE164: "+919876543210",
	}, now)
	require.NoError(t, err)
	require.Equal(t, crmlead.SourcePurchased, bought.Source())
}
