//go:build integration

// arch-test:no-timeout-needed — per-test clone database; a handful of short tenant-scoped txs.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// SQL-contract: ListPickingLinesForOrder answers what an order holds now, by product name then first expiry,
// and nothing once the hold is released.
func TestPickingList_IsTheOrdersCurrentHold(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	p, b := rig.seedStockedBatch(t, 100)
	orderID := uuid.NewString()
	_, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{
		TenantID: rig.tid, OrderID: orderID, RequestID: uuid.New(), ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 40}},
	})
	require.NoError(t, err)
	handler := query.NewPickingListHandler(rig.movements)

	lines, err := handler.Handle(t.Context(), query.PickingListQuery{TenantID: rig.tid, OrderID: orderID})
	require.NoError(t, err)
	require.Equal(t, []query.PickingLine{{
		ProductName: "Res Drug", BatchNumber: b.BatchNumber(), ExpiryDate: b.ExpiryDate(), Quantity: 40,
	}}, lines)

	_, err = rig.release.Handle(rig.ctx, command.ReleaseOrderStockCommand{
		TenantID: rig.tid, OrderID: orderID, ActorMembershipID: rig.actor, Reason: "order cancelled",
	})
	require.NoError(t, err)
	lines, err = handler.Handle(t.Context(), query.PickingListQuery{TenantID: rig.tid, OrderID: orderID})
	require.NoError(t, err)
	require.Empty(t, lines)
}
