package command_test

import (
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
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

func TestLogStockMovementHandler_HappyPath_Inbound(t *testing.T) {
	t.Parallel()
	productRepo := newFakeProductRepo()
	batchRepo := newFakeBatchRepo()
	movementRepo := newFakeMovementRepo()
	uow := &fakeUoW{}
	tid := newTenantID(t)
	actor := newMembershipID(t)
	p := seedProduct(t, productRepo, tid, actor, "MV-1")
	b := seedBatch(t, batchRepo, p, actor, "LOT-1")
	h := command.NewLogStockMovementHandler(uow, batchRepo, movementRepo, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)

	out, err := h.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID:          tid,
		BatchID:           b.ID(),
		ActorMembershipID: actor,
		Type:              batch.MovementInbound,
		Quantity:          100,
		Reason:            "initial inbound",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if out.QuantityOnHandAfter != 100 {
		t.Fatalf("QuantityOnHandAfter: got %d want 100", out.QuantityOnHandAfter)
	}
	if movementRepo.AddCalls != 1 {
		t.Fatalf("movementRepo.AddCalls: got %d want 1", movementRepo.AddCalls)
	}
	if uow.Runs() != 1 {
		t.Fatalf("UoW runs (no contention): got %d want 1", uow.Runs())
	}
}

// Outbound: caller passes positive magnitude, ledger stores it negative.
func TestLogStockMovementHandler_OutboundSignsQuantityNegative(t *testing.T) {
	t.Parallel()
	productRepo := newFakeProductRepo()
	batchRepo := newFakeBatchRepo()
	movementRepo := newFakeMovementRepo()
	uow := &fakeUoW{}
	tid := newTenantID(t)
	actor := newMembershipID(t)
	p := seedProduct(t, productRepo, tid, actor, "MV-OUT")
	b := seedBatch(t, batchRepo, p, actor, "LOT-OUT")
	if err := b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow); err != nil {
		t.Fatalf("seed inbound: %v", err)
	}
	_ = b.PullEvents()

	h := command.NewLogStockMovementHandler(uow, batchRepo, movementRepo, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
	_, err := h.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID:          tid,
		BatchID:           b.ID(),
		ActorMembershipID: actor,
		Type:              batch.MovementOutbound,
		Quantity:          30, // positive magnitude → ledger -30
		Reason:            "dispatch",
	})
	if err != nil {
		t.Fatalf("Handle outbound: %v", err)
	}
	// Confirm the signed convention on the persisted movement.
	if len(movementRepo.Movements) != 1 {
		t.Fatalf("movement count: %d", len(movementRepo.Movements))
	}
	for _, m := range movementRepo.Movements {
		if m.Quantity() != -30 {
			t.Fatalf("Outbound stored quantity: got %d want -30 (signed ledger convention)", m.Quantity())
		}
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

// Insufficient stock surfaces directly — no retry (domain reject, not
// optimistic concurrency).
func TestLogStockMovementHandler_InsufficientStock_NoRetry(t *testing.T) {
	t.Parallel()
	productRepo := newFakeProductRepo()
	batchRepo := newFakeBatchRepo()
	movementRepo := newFakeMovementRepo()
	uow := &fakeUoW{}
	tid := newTenantID(t)
	actor := newMembershipID(t)
	p := seedProduct(t, productRepo, tid, actor, "MV-LOW")
	b := seedBatch(t, batchRepo, p, actor, "LOT-LOW") // on-hand = 0

	h := command.NewLogStockMovementHandler(uow, batchRepo, movementRepo, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
	_, err := h.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID:          tid,
		BatchID:           b.ID(),
		ActorMembershipID: actor,
		Type:              batch.MovementOutbound,
		Quantity:          50,
		Reason:            "underflow",
	})
	if !errors.Is(err, batch.ErrInsufficientStock) {
		t.Fatalf("err: got %v want ErrInsufficientStock", err)
	}
	// UoW ran exactly once — no retry on a domain reject.
	if uow.Runs() != 1 {
		t.Fatalf("UoW runs on insufficient-stock (no retry): got %d want 1", uow.Runs())
	}
	if movementRepo.AddCalls != 0 {
		t.Fatalf("movement MUST NOT be persisted on reject: addCalls=%d", movementRepo.AddCalls)
	}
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

// Review G2 mutant: stock received into a batch that is already past the company
// sellable cut-off (but not past its printed expiry) is accepted with the
// past_sellable_cutoff warning; stock into a sellable batch carries none.
func TestLogStockMovementHandler_InboundPastTheCutoffWarns(t *testing.T) {
	t.Parallel()
	pol := commercepolicy.Default()
	pol.Expiry.StopMonthsBefore = 3
	for name, tc := range map[string]struct {
		expiry time.Time
		want   []string
	}{
		"inside the cut-off": {time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC), []string{command.WarningPastSellableCutoff}},
		"sellable":           {time.Date(2027, 6, 30, 0, 0, 0, 0, time.UTC), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			batches := newFakeBatchRepo()
			actor := newMembershipID(t)
			tid := newTenantID(t)
			p := seedProduct(t, newFakeProductRepo(), tid, actor, "SKU-WARN")
			b := seedBatchExpiryStock(t, batches, p, actor, "LOT-W", tc.expiry, 5)
			h := command.NewLogStockMovementHandler(&fakeUoW{}, batches, newFakeMovementRepo(), policytest.With(pol), func() time.Time { return fixedNow }, testNewMovementID)
			res, err := h.Handle(t.Context(), command.LogStockMovementCommand{
				TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementInbound, Quantity: 1, Reason: "grn",
			})
			require.NoError(t, err)
			require.Equal(t, tc.want, res.Warnings)
		})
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
		{"an unknown direction is refused", "sideways", 0, 0, batch.ErrDirectionInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			batches, movements := newFakeBatchRepo(), newFakeMovementRepo()
			tid, actor := newTenantID(t), newMembershipID(t)
			p := seedProduct(t, newFakeProductRepo(), tid, actor, "ADJ")
			b := seedBatch(t, batches, p, actor, "LOT-ADJ")
			require.NoError(t, b.ApplyMovement(batch.MovementInbound, 100, fixedNow, fixedNow))
			_ = b.PullEvents()
			h := command.NewLogStockMovementHandler(&fakeUoW{}, batches, movements, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)

			out, err := h.Handle(t.Context(), command.LogStockMovementCommand{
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
			require.Equal(t, tc.wantOnHand, out.QuantityOnHandAfter)
			for _, m := range movements.Movements {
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
	h := command.NewLogStockMovementHandler(&fakeUoW{}, batches, movements, policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
	_, err := h.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementAdjustment,
		Quantity: 11, Direction: batch.DirectionDown, Reason: "recount",
	})
	require.ErrorIs(t, err, batch.ErrInsufficientStock)
}

func TestLogStockMovement_OtherTypesRefuseADirection(t *testing.T) {
	t.Parallel()
	batches := newFakeBatchRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), tid, actor, "ADJ3")
	b := seedBatch(t, batches, p, actor, "LOT-ADJ3")
	h := command.NewLogStockMovementHandler(&fakeUoW{}, batches, newFakeMovementRepo(), policytest.Default(), func() time.Time { return fixedNow }, testNewMovementID)
	_, err := h.Handle(t.Context(), command.LogStockMovementCommand{
		TenantID: tid, BatchID: b.ID(), ActorMembershipID: actor, Type: batch.MovementInbound,
		Quantity: 5, Direction: batch.DirectionUp, Reason: "x",
	})
	require.ErrorIs(t, err, batch.ErrDirectionNotAllowed)
	require.Empty(t, batch.DirectionOfLedger(batch.MovementInbound, 5), "only an adjustment has a direction")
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
