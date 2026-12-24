//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// A purchase pending for 6 minutes is stalled; 4 minutes is not yet; a settled one never is, however old.
func TestPlatformLeadRepository_CountStalledPurchases(t *testing.T) {
	t.Parallel()
	pool := platformPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewPlatformLeadRepository(pool, tx)
	leadID := seedPlatformLead(t, repo, adapters.NewUnverifiedContactRepository(pool, tx), tx)
	// a clock no other test writes; an earlier run's rows stay, so the count is read as a delta
	now := time.Date(1990, 1, 1, 12, 0, 0, 0, time.UTC)
	count := func() int64 {
		t.Helper()
		n, err := repo.CountStalledPurchases(t.Context(), now.Add(-messaging.SagaStallAfter))
		require.NoError(t, err)
		return n
	}
	before := count()

	member := unverifiedcontact.MembershipID(ids.NewV7().String())
	require.NoError(t, repo.UpdateByID(t.Context(), leadID, func(l *platformlead.PlatformLead) (bool, error) {
		for _, age := range []time.Duration{6 * time.Minute, 4 * time.Minute} {
			if err := l.RequestPurchase(platformlead.PurchaseID(ids.NewV7().String()), platformlead.TenantID(ids.NewV7().String()), member, now.Add(-age)); err != nil {
				return false, err
			}
		}
		// settled, however old
		return true, platformleadtest.Buy(l, ids.NewV7().String(), platformlead.TenantID(ids.NewV7().String()), member, 50000, now.Add(-time.Hour))
	}))

	require.Equal(t, int64(1), count()-before, "the purchase pending for 6 minutes only")
}
