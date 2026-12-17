package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest/stockrequesttest"
)

// seedNumberless lands an imported batch with every printed value but its number, holding qty.
func seedNumberless(t *testing.T, repo *batchtest.FakeRepository, p *product.Product, actor membership.ID, sourceKey string, qty int64) *batch.Batch {
	t.Helper()
	mrp := int64(12050)
	b, err := batch.NewImported(testNewBatchID(), p.ID(), p.TenantID(), actor, uuid.Nil,
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: sourceKey},
		batch.ImportSpec{ExpiryDate: time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC), MRPPaise: &mrp}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, qty, fixedNow, fixedNow))
	require.NoError(t, repo.Add(t.Context(), b))
	return b
}

func numberGap(b *batch.Batch, action completeness.Action) completeness.MissingError {
	return completeness.MissingError{Kind: completeness.KindBatch, RecordID: b.ID().String(), RecordName: b.Name(),
		Field: batch.FieldBatchNumber, Action: action}
}

// Allocation: FEFO never offers a batch without its number; the shortfall names it as the gap.
func TestReserveOrderStock_ANumberlessBatchIsNeverAllocatedAndIsTheGap(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-NBN-1")
	b := seedNumberless(t, batches, p, actor, "1001|||", 50)

	h := command.NewReserveOrderStockHandler(&fakeUoW{}, batches, movements, &fakeReservationLedger{}, stockrequesttest.NewFakeRepository(), &fakeEnqueuer{}, policytest.Default(), fixedClock, testNewMovementID)
	res, err := h.Handle(t.Context(), command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 5}},
	})
	require.NoError(t, err)
	require.False(t, res.Reserved)
	require.Len(t, res.Shortfalls, 1)
	require.Zero(t, res.Shortfalls[0].AvailableQuantity, "numberless stock is not available to sell")
	require.NotNil(t, res.Gap)
	require.Equal(t, numberGap(b, completeness.ActionSelling), *res.Gap)
	require.Zero(t, b.QuantityReserved())
}

// Dispatch: a hold on a batch without its number never ships (unreachable through a reservation,
// kept as the rule, as the expiry is).
func TestShipOrderStock_ABatchWithoutItsNumberNeverShips(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-NBN-2")
	b := seedNumberless(t, batches, p, actor, "1001|||", 50)
	ledger := &fakeReservationLedger{outstanding: []stockmovement.OutstandingReservation{{BatchID: b.ID(), ProductID: p.ID(), Quantity: 5}}}

	h := command.NewShipOrderStockHandler(batches, movements, ledger, policytest.Default(), fixedClock, testNewMovementID)
	_, err := h.Handle(t.Context(), command.ShipOrderStockCommand{
		TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor,
		Expected: []command.ProductQuantity{{ProductID: p.ID().String(), Quantity: 5}},
	})
	gap, ok := errors.AsType[*completeness.MissingError](err)
	require.True(t, ok, "err = %v", err)
	require.Equal(t, numberGap(b, completeness.ActionSelling), *gap)
	require.Equal(t, int64(50), b.QuantityOnHand(), "nothing left")
	require.Zero(t, movements.AddCalls)
}

// A logged sale out of a numberless batch is the gap; a count correction is not a sale.
func TestLogStockMovementHandler_ABatchWithoutItsNumberNeverLeavesAsASale(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-NBN-3")
	b := seedNumberless(t, batches, p, actor, "1001|||", 10)
	h := command.NewLogStockMovementHandler(&fakeUoW{}, batches, movements, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
	log := func(mt batch.MovementType, dir batch.Direction) error {
		_, err := h.Handle(t.Context(), command.LogStockMovementCommand{
			TenantID: p.TenantID(), BatchID: b.ID(), ActorMembershipID: actor, Type: mt, Direction: dir, Quantity: 1, Reason: "count",
		})
		return err
	}

	require.NoError(t, log(batch.MovementInbound, ""))
	require.NoError(t, log(batch.MovementAdjustment, batch.DirectionDown))
	gap, ok := errors.AsType[*completeness.MissingError](log(batch.MovementOutbound, ""))
	require.True(t, ok)
	require.Equal(t, numberGap(b, completeness.ActionSelling), *gap)
}

// The number is named before the expiry: it is the first field the batch shows.
func TestLogStockMovementHandler_TheNumberIsNamedBeforeTheExpiry(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-NBN-4")
	b, err := batch.NewImported(testNewBatchID(), p.ID(), p.TenantID(), actor, uuid.Nil, bulkimport.Origin{ImportID: uuid.New(), SourceKey: "1001|||"}, batch.ImportSpec{}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, batches.Add(t.Context(), b))
	h := command.NewLogStockMovementHandler(&fakeUoW{}, batches, movements, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
	require.NoError(t, func() error {
		_, e := h.Handle(t.Context(), command.LogStockMovementCommand{TenantID: p.TenantID(), BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementInbound, Quantity: 3, Reason: "count"})
		return e
	}())
	_, err = h.Handle(t.Context(), command.LogStockMovementCommand{TenantID: p.TenantID(), BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementOutbound, Quantity: 1, Reason: "sale"})
	gap, ok := errors.AsType[*completeness.MissingError](err)
	require.True(t, ok, "err = %v", err)
	require.Equal(t, batch.FieldBatchNumber, gap.Field)
	require.Equal(t, "1001|||", gap.RecordName, "a numberless batch is named by its source key")
}
