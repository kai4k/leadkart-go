//go:build integration

// arch-test:no-timeout-needed — per-test clone database; a handful of short tenant-scoped txs.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
)

// With fulfilment.hold_keeps_available a short order is still answered short, and what there is stays
// reserved for it; asking again holds the same units once.
func TestReserveStock_ShortKeepsTheAvailableUnitsWhenTheCompanySaysSo(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	p, b := rig.seedStockedBatch(t, 10)
	policy := commercepolicy.Default()
	policy.Fulfilment.HoldKeepsAvailable = true
	reserve := command.NewReserveOrderStockHandler(rig.tx, rig.batches, rig.movements, rig.movements, rig.requests, rig.enq,
		policytest.With(policy), rig.clk, rig.newMID)
	orderID := uuid.NewString()

	for range 2 {
		res, err := reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{
			TenantID: rig.tid, OrderID: orderID, RequestID: uuid.New(), ActorMembershipID: rig.actor,
			Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 40}},
		})
		require.NoError(t, err)
		require.False(t, res.Reserved)
		require.Len(t, res.Shortfalls, 1)
		require.Equal(t, int64(10), res.Shortfalls[0].AvailableQuantity)
		require.Equal(t, int64(10), rig.reserved(t, b))
	}
}
