package command_test

import (
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest/stockrequesttest"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestLogStockMovement_ApprovedInbound(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), tid, actor, "MV-1")
	b := seedBatch(t, batches, p, actor, "LOT-1")

	require.NoError(t, approved(t, batches, movements, command.LogStockMovementCommand{
		TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementInbound, Quantity: 100, Reason: "initial inbound",
	}))
	require.Len(t, movements.Movements, 1)
	for _, m := range movements.Movements {
		require.Equal(t, int64(100), m.QuantityOnHandAfter())
	}
}

// Outbound: caller passes positive magnitude, ledger stores it negative.
func TestLogStockMovement_ApprovedOutboundSignsQuantityNegative(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), tid, actor, "MV-OUT")
	b := seedBatch(t, batches, p, actor, "LOT-OUT")
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow))
	_ = b.PullEvents()

	require.NoError(t, approved(t, batches, movements, command.LogStockMovementCommand{
		TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementOutbound, Quantity: 30, Reason: "dispatch",
	}))
	require.Len(t, movements.Movements, 1)
	for _, m := range movements.Movements {
		require.Equal(t, int64(-30), m.Quantity(), "signed ledger convention")
	}
}

// Invalid type → ErrInvalid (early reject, no UoW entry).
func TestLogStockMovementHandler_InvalidType_ReturnsErrInvalid(t *testing.T) {
	t.Parallel()
	productRepo := newFakeProductRepo()
	batchRepo := newFakeBatchRepo()
	movementRepo := newFakeMovementRepo()
	uow := &fakeUoW{}
	tid := newTenantID(t)
	actor := newMembershipID(t)
	p := seedProduct(t, productRepo, tid, actor, "MV-BADTYPE")
	b := seedBatch(t, batchRepo, p, actor, "LOT-BT")

	h := command.NewLogStockMovementHandler(uow, batchRepo, movementRepo, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
	_, err := h.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID:          tid,
		BatchID:           b.ID(),
		ActorMembershipID: actor,
		Type:              batch.MovementType("garbage"),
		Quantity:          1,
		Reason:            "bad",
	})
	if !errors.Is(err, batch.ErrInvalid) {
		t.Fatalf("err: got %v want ErrInvalid", err)
	}
	if uow.Runs() != 0 {
		t.Fatalf("UoW MUST NOT run on early-reject: got %d", uow.Runs())
	}
}

// Zero magnitude → ErrInvalid (early reject).
func TestLogStockMovementHandler_ZeroQuantity_ReturnsErrInvalid(t *testing.T) {
	t.Parallel()
	productRepo := newFakeProductRepo()
	batchRepo := newFakeBatchRepo()
	movementRepo := newFakeMovementRepo()
	uow := &fakeUoW{}
	tid := newTenantID(t)
	actor := newMembershipID(t)
	p := seedProduct(t, productRepo, tid, actor, "MV-ZERO")
	b := seedBatch(t, batchRepo, p, actor, "LOT-Z")

	h := command.NewLogStockMovementHandler(uow, batchRepo, movementRepo, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
	_, err := h.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID:          tid,
		BatchID:           b.ID(),
		ActorMembershipID: actor,
		Type:              batch.MovementInbound,
		Quantity:          0,
		Reason:            "zero",
	})
	if !errors.Is(err, batch.ErrInvalid) {
		t.Fatalf("err: got %v want ErrInvalid", err)
	}
	if uow.Runs() != 0 {
		t.Fatalf("UoW MUST NOT run on zero-qty reject: got %d", uow.Runs())
	}
}

func TestLogStockMovement_ApprovedOutboundBeyondTheStockIsInsufficientStock(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), tid, actor, "MV-LOW")
	b := seedBatch(t, batches, p, actor, "LOT-LOW") // on-hand = 0

	err := approved(t, batches, movements, command.LogStockMovementCommand{
		TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementOutbound, Quantity: 50, Reason: "underflow",
	})
	require.ErrorIs(t, err, batch.ErrInsufficientStock)
	require.Zero(t, movements.AddCalls)
}

// Negative magnitude rejected early: caller supplies magnitude, handler picks
// the sign.
func TestLogStockMovementHandler_NegativeMagnitude_ReturnsErrInvalid(t *testing.T) {
	t.Parallel()
	productRepo := newFakeProductRepo()
	batchRepo := newFakeBatchRepo()
	movementRepo := newFakeMovementRepo()
	uow := &fakeUoW{}
	tid := newTenantID(t)
	actor := newMembershipID(t)
	p := seedProduct(t, productRepo, tid, actor, "MV-NEG")
	b := seedBatch(t, batchRepo, p, actor, "LOT-NEG")

	h := command.NewLogStockMovementHandler(uow, batchRepo, movementRepo, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
	_, err := h.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID:          tid,
		BatchID:           b.ID(),
		ActorMembershipID: actor,
		Type:              batch.MovementInbound,
		Quantity:          -5,
		Reason:            "wrong sign",
	})
	if !errors.Is(err, batch.ErrInvalid) {
		t.Fatalf("err: got %v want ErrInvalid (negative magnitude)", err)
	}
}

// C-6: an adjustment says which way it goes. Up adds the magnitude, down takes it away (under the same
// insufficient-stock rule as stock out), and a movement of any other type refuses a direction. The
// direction is the batch.Direction value object; its refusals are typed (RG2-M13), so the port maps them
// to the three codes without a second copy of the rule.
func TestLogStockMovement_AdjustmentDirection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		direction batch.Direction
		wantOnHand,
		wantLedger int64
		wantErr error
	}{
		{"up adds the count", batch.DirectionUp, 130, 30, nil},
		{"down takes it away", batch.DirectionDown, 70, -30, nil},
		{"a direction is required", "", 0, 0, batch.ErrDirectionRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
			tid, actor := newTenantID(t), newMembershipID(t)
			p := seedProduct(t, newFakeProductRepo(), tid, actor, "ADJ")
			b := seedBatch(t, batches, p, actor, "LOT-ADJ")
			require.NoError(t, b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow))
			_ = b.PullEvents()
			err := approved(t, batches, movements, command.LogStockMovementCommand{
				TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementAdjustment,
				Quantity: 30, Direction: tc.direction, Reason: "stock count",
			})
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				require.ErrorIs(t, err, batch.ErrInvalid, "every direction refusal is also a validation error")
				require.Empty(t, movements.Movements)
				return
			}
			require.NoError(t, err)
			require.Len(t, movements.Movements, 1)
			for _, m := range movements.Movements {
				require.Equal(t, tc.wantOnHand, m.QuantityOnHandAfter())
				require.Equal(t, tc.wantLedger, m.Quantity(), "the ledger row carries the signed count")
				require.Equal(t, tc.direction, batch.DirectionOfLedger(batch.MovementAdjustment, m.Quantity()), "the read side derives the same direction")
			}
		})
	}
}

func TestLogStockMovement_AdjustmentDownBelowTheHeldUnitsIsInsufficientStock(t *testing.T) {
	t.Parallel()
	batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), tid, actor, "ADJ2")
	b := seedBatch(t, batches, p, actor, "LOT-ADJ2")
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow))
	_ = b.PullEvents()
	err := approved(t, batches, movements, command.LogStockMovementCommand{
		TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementAdjustment,
		Quantity: 11, Direction: batch.DirectionDown, Reason: "recount",
	})
	require.ErrorIs(t, err, batch.ErrInsufficientStock)
}

// seedNumberless lands an imported batch with every printed value but its number, holding qty.
func seedNumberless(t *testing.T, repo *batchtest.FakeRepository, p *product.Product, actor memberid.ID, sourceKey string, qty int64) *batch.Batch {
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
	log := func(mt batch.MovementType, dir batch.Direction) error {
		return approved(t, batches, movements, command.LogStockMovementCommand{
			TenantID: p.TenantID(), BatchID: b.ID(), ActorMembershipID: actor, Type: mt, Direction: dir, Quantity: 1, Reason: "count",
		})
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
	log := func(mt batch.MovementType, qty int64) error {
		return approved(t, batches, movements, command.LogStockMovementCommand{TenantID: p.TenantID(), BatchID: b.ID(), ActorMembershipID: actor, Type: mt, Quantity: qty, Reason: "count"})
	}
	require.NoError(t, log(batch.MovementInbound, 3))
	gap, ok := errors.AsType[*completeness.MissingError](log(batch.MovementOutbound, 1))
	require.True(t, ok)
	require.Equal(t, batch.FieldBatchNumber, gap.Field)
	require.Equal(t, "1001|||", gap.RecordName, "a numberless batch is named by its source key")
}
