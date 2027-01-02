//go:build integration

// arch-test:no-timeout-needed — per-test clone database; a few short tenant-scoped txs.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// The moment a delivery was taken back is what makes a late delivered event stale, so it must survive a reload.
//
// SQL-contract: delivery_corrected_at column round trip
func TestOrderRepository_KeepsWhenADeliveryWasTakenBack(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	repo := adapters.NewOrderRepository(pool, pg.NewTransactor(pool))
	tid := tenancy.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tid)
	seeded := seedOrderAt(t, repo, tid, uuid.NewString(), time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC))
	corrected := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)

	require.NoError(t, repo.UpdateByID(ctx, tid, seeded.ID(), func(o *order.Order) (bool, error) {
		return o.UndoDelivery(corrected), nil
	}))

	got, err := repo.GetByID(ctx, tid, seeded.ID())
	require.NoError(t, err)
	require.NotNil(t, got.DeliveryCorrectedAt())
	require.True(t, corrected.Equal(*got.DeliveryCorrectedAt()))
}
