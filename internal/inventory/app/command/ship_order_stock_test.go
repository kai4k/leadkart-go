package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// shipRig is a product with one batch holding 40 units, 10 of them reserved for the order.
type shipRig struct {
	h      command.ShipOrderStockHandler
	b      *batch.Batch
	cmd    command.ShipOrderStockCommand
	ledger *fakeReservationLedger
}

func newShipRig(t *testing.T, expected int64) (shipRig, *stockmovementCount) {
	t.Helper()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-SHIP-1")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 40)
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 10, fixedNow, fixedNow))
	ledger := &fakeReservationLedger{outstanding: []stockmovement.OutstandingReservation{{BatchID: b.ID(), ProductID: p.ID(), Quantity: 10}}}
	h := command.NewShipOrderStockHandler(batches, movements, ledger, policytest.Default(), fixedClock, testNewMovementID)
	rig := shipRig{h: h, b: b, ledger: ledger, cmd: command.ShipOrderStockCommand{
		TenantID: p.TenantID(), OrderID: "order-1", ActorMembershipID: actor,
		Expected: []command.ProductQuantity{{ProductID: p.ID().String(), Quantity: expected}},
	}}
	return rig, &stockmovementCount{count: func() int { return len(movements.Movements) }}
}

type stockmovementCount struct{ count func() int }

func TestShipOrderStock_ShipsExactlyWhatWasConfirmed(t *testing.T) {
	t.Parallel()
	rig, moves := newShipRig(t, 10)
	res, err := rig.h.Handle(t.Context(), rig.cmd)
	require.NoError(t, err)
	require.Equal(t, 1, res.BatchCount)
	require.EqualValues(t, 30, rig.b.QuantityOnHand())
	require.EqualValues(t, 0, rig.b.QuantityReserved())
	require.Equal(t, 2, moves.count(), "the released hold and the outbound")
}

func TestShipOrderStock_RefusesAMismatchedHold(t *testing.T) {
	t.Parallel()
	rig, moves := newShipRig(t, 12) // confirmed 12, holds 10
	_, err := rig.h.Handle(t.Context(), rig.cmd)
	require.ErrorIs(t, err, command.ErrOrderStockMismatch)
	require.EqualValues(t, 40, rig.b.QuantityOnHand())
	require.EqualValues(t, 10, rig.b.QuantityReserved())
	require.Zero(t, moves.count())
}

func TestShipOrderStock_RefusesNoHold(t *testing.T) {
	t.Parallel()
	rig, moves := newShipRig(t, 10)
	rig.ledger.outstanding = nil
	_, err := rig.h.Handle(t.Context(), rig.cmd)
	require.ErrorIs(t, err, command.ErrOrderStockNotHeld)
	require.EqualValues(t, 40, rig.b.QuantityOnHand())
	require.Zero(t, moves.count())
}
