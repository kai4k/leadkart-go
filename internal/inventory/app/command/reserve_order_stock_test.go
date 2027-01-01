package command_test

import (
	"context"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest/stockrequesttest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// testOrigin is the provenance of one imported record: a fresh import and a source key of its own.
func testOrigin() bulkimport.Origin {
	return bulkimport.Origin{ImportID: uuid.New(), SourceKey: uuid.NewString()}
}

type reserveRig struct {
	batches  *batchtest.FakeRepository
	requests *stockrequesttest.FakeRepository
	outbox   *fakeEnqueuer
	handler  command.ReserveOrderStockHandler
	actor    memberid.ID
	product  *product.Product
}

func newReserveRig(t *testing.T) reserveRig {
	t.Helper()
	r := reserveRig{
		batches:  newFakeBatchRepo(),
		requests: stockrequesttest.NewFakeRepository(),
		outbox:   &fakeEnqueuer{},
		actor:    newMembershipID(t),
	}
	r.product = seedProduct(t, newFakeProductRepo(), newTenantID(t), r.actor, "SKU-ANS")
	r.handler = command.NewReserveOrderStockHandler(&fakeUoW{}, r.batches, newFakeMovementRepo(), &fakeReservationLedger{},
		r.requests, r.outbox, policytest.Default(), fixedClock, testNewMovementID)
	return r
}

func (r reserveRig) command(p *product.Product, qty int64) command.ReserveOrderStockCommand {
	return command.ReserveOrderStockCommand{RequestID: uuid.New(), TenantID: p.TenantID(), OrderID: uuid.NewString(),
		ActorMembershipID: r.actor, Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: qty}}}
}

func (r reserveRig) row(t *testing.T, cmd command.ReserveOrderStockCommand) *stockrequest.Request {
	t.Helper()
	row, err := r.requests.GetByID(t.Context(), cmd.TenantID, stockrequest.ID(cmd.RequestID.String()))
	require.NoError(t, err)
	return row
}

func TestReserveOrderStock_AnswersHeldWithAllocations(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	second := seedProduct(t, newFakeProductRepo(), r.product.TenantID(), r.actor, "SKU-ANS-2")
	b1 := seedBatchWithStock(t, r.batches, r.product, r.actor, "B1", 30)
	b2 := seedBatchLaterExpiryWithStock(t, r.batches, r.product, r.actor, "B2", 50)
	b3 := seedBatchWithStock(t, r.batches, second, r.actor, "C1", 10)
	cmd := r.command(r.product, 40)
	cmd.Lines = append(cmd.Lines, command.ReserveLine{ProductID: second.ID(), Quantity: 5})

	res, err := r.handler.Handle(t.Context(), cmd)

	require.NoError(t, err)
	require.True(t, res.Reserved)
	require.Len(t, r.outbox.events, 1)
	held, ok := r.outbox.events[0].(integrationevents.OrderStockReservedV1)
	require.True(t, ok)
	require.Equal(t, cmd.OrderID, held.OrderID.String())
	require.Equal(t, cmd.RequestID, held.ReservationRequestID)
	require.Equal(t, cmd.TenantID.String(), held.TenantIDClaim.String())
	got := map[string]int64{}
	for _, a := range held.Allocations {
		got[a.BatchID.String()] = a.Quantity
	}
	require.Equal(t, map[string]int64{b1.ID().String(): 30, b2.ID().String(): 10, b3.ID().String(): 5}, got)
	require.Equal(t, stockrequest.OutcomeDone, r.row(t, cmd).Outcome())
}

func TestOrderStockReserved_CarriesThePrintedBatchFacts(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	b := seedBatchExpiryMrpStock(t, r.batches, r.product, r.actor, "B-7", time.Date(2028, 3, 31, 0, 0, 0, 0, time.UTC), 12050, 10)

	_, err := r.handler.Handle(t.Context(), r.command(r.product, 4))

	require.NoError(t, err)
	held, ok := r.outbox.events[0].(integrationevents.OrderStockReservedV1)
	require.True(t, ok)
	require.Equal(t, []integrationevents.ReservedAllocation{{
		ProductID: uuid.MustParse(r.product.ID().String()), BatchID: uuid.MustParse(b.ID().String()), BatchNumber: "B-7",
		ManufacturerName: "Acme", ExpiryMonth: "2028-03", ManufacturedOn: "2026-01-01", MRPPaise: 12050, Quantity: 4,
	}}, held.Allocations)
	require.Equal(t, fixedNow.UTC(), held.ReservedAtUTC)
}

func TestReserveOrderStock_ShortfallIsDecidedOnce(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	cmd := r.command(r.product, 40)
	first, err := r.handler.Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Len(t, first.Shortfalls, 1)
	row := r.row(t, cmd)
	require.Equal(t, stockrequest.OutcomeRefused, row.Outcome())
	require.Equal(t, stockrequest.ReasonStockShort, row.Reason())
	// the stock arrives, then the confirm is redelivered
	b := seedBatchWithStock(t, r.batches, r.product, r.actor, "B1", 100)

	again, err := r.handler.Handle(t.Context(), cmd)

	require.NoError(t, err)
	require.False(t, again.Reserved)
	require.False(t, again.Voided)
	require.Equal(t, first.Shortfalls, again.Shortfalls)
	require.Zero(t, b.QuantityReserved(), "a decided request never reserves later")
	require.Len(t, r.outbox.events, 2)
	require.Equal(t, r.outbox.events[0], r.outbox.events[1], "the same answer again")
	failed, ok := r.outbox.events[0].(integrationevents.StockReservationFailedV1)
	require.True(t, ok)
	require.Equal(t, cmd.RequestID, failed.ReservationRequestID)
}

func TestReserveOrderStock_ShortfallNamesTheGap(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	mrp := int64(12050)
	b, err := batch.NewImported(testNewBatchID(), r.product.ID(), r.product.TenantID(), r.actor, uuid.Nil,
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "NOEXP"},
		batch.ImportSpec{BatchNumber: "B-NOEXP", MRPPaise: &mrp}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 50, fixedNow, fixedNow))
	require.NoError(t, r.batches.Add(t.Context(), b))

	_, err = r.handler.Handle(t.Context(), r.command(r.product, 5))

	require.NoError(t, err)
	failed, ok := r.outbox.events[0].(integrationevents.StockReservationFailedV1)
	require.True(t, ok)
	require.Equal(t, &integrationevents.ReservationGap{
		BatchID: uuid.MustParse(b.ID().String()), BatchNumber: "B-NOEXP", Field: batch.FieldExpiryDate,
	}, failed.Gap)
}

func TestReserveOrderStock_RedeliveredHeldIsAnsweredAgain(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	b := seedBatchWithStock(t, r.batches, r.product, r.actor, "B1", 100)
	cmd := r.command(r.product, 10)
	_, err := r.handler.Handle(t.Context(), cmd)
	require.NoError(t, err)

	again, err := r.handler.Handle(t.Context(), cmd)

	require.NoError(t, err)
	require.True(t, again.AlreadyReserved)
	require.EqualValues(t, 10, b.QuantityReserved())
	require.Len(t, r.outbox.events, 2)
	require.Equal(t, r.outbox.events[0], r.outbox.events[1])
}

func TestReserveOrderStock_VoidedRequestAnswersNothing(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	cmd := r.command(r.product, 10)
	voided, err := stockrequest.NewRefused(stockrequest.ID(cmd.RequestID.String()), cmd.TenantID, stockrequest.KindOrderReservation,
		cmd.OrderID, stockrequest.ReasonOrderReopened, []byte(`{}`), r.actor, fixedNow)
	require.NoError(t, err)
	require.NoError(t, r.requests.Add(t.Context(), voided))

	res, err := r.handler.Handle(t.Context(), cmd)

	require.NoError(t, err)
	require.True(t, res.Voided)
	require.Empty(t, r.outbox.events)
}

// ----- fakes for the reservation-specific ports ------------------------------

type fakeReservationLedger struct {
	outstanding []stockmovement.OutstandingReservation
	listErr     error
}

func (f *fakeReservationLedger) ListOutstandingReservationsForOrder(context.Context, tenancy.ID, string) ([]stockmovement.OutstandingReservation, error) {
	return f.outstanding, f.listErr
}

type fakeEnqueuer struct{ events []integrationevents.Event }

func (f *fakeEnqueuer) EnqueueInTx(_ context.Context, events ...integrationevents.Event) error {
	f.events = append(f.events, events...)
	return nil
}

var (
	_ command.ReservationLedger = (*fakeReservationLedger)(nil)
	_ command.OutboxEnqueuer    = (*fakeEnqueuer)(nil)
)

func fixedClock() time.Time { return fixedNow }

// ----- ReserveOrderStock -----------------------------------------------------

func TestReserveOrderStock_ReservesAcrossFefoBatches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	uow := &fakeUoW{}
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	ledger := &fakeReservationLedger{}
	enq := &fakeEnqueuer{}
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-RES-1")
	b1 := seedBatchWithStock(t, batches, p, actor, "B1", 30)
	b2 := seedBatchLaterExpiryWithStock(t, batches, p, actor, "B2", 50)

	h := command.NewReserveOrderStockHandler(uow, batches, movements, ledger, stockrequesttest.NewFakeRepository(), enq, policytest.Default(), fixedClock, testNewMovementID)
	res, err := h.Handle(ctx, command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID:          p.TenantID(),
		OrderID:           uuid.NewString(),
		ActorMembershipID: actor,
		Lines:             []command.ReserveLine{{ProductID: p.ID(), Quantity: 40}},
	})
	require.NoError(t, err)
	require.True(t, res.Reserved)
	require.Empty(t, res.Shortfalls)
	// FEFO: b1 (earlier expiry) takes 30, b2 takes the remaining 10.
	require.Equal(t, int64(30), b1.QuantityReserved())
	require.Equal(t, int64(10), b2.QuantityReserved())
	require.Equal(t, fixedClock().UTC(), b1.CommittedAt(), "a reservation commits each batch it holds")
	require.Equal(t, fixedClock().UTC(), b2.CommittedAt())
	require.Equal(t, 2, countMovements(movements, batch.MovementReservation))
	require.Len(t, enq.events, 1, "the held answer")
}

// TestReserveOrderStock_NeverAllocatesABatchPrintedBelowTheSaleRate is the DPCO rule at the point
// stock is allocated (APR-I5): B1 expires first but is printed at ₹90, B2 at ₹100; an order selling
// at ₹95 skips B1 and takes B2 (FEFO among the batches whose MRP covers the rate); when only B1 could
// fill it, it is a shortfall and nothing is reserved.
func TestReserveOrderStock_NeverAllocatesABatchPrintedBelowTheSaleRate(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (command.ReserveOrderStockHandler, *batch.Batch, *batch.Batch, *fakeEnqueuer, command.ReserveLine, tenancy.ID) {
		t.Helper()
		batches := newFakeBatchRepo()
		actor := newMembershipID(t)
		p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-DPCO")
		b1 := seedBatchExpiryMrpStock(t, batches, p, actor, "B1", time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC), 9000, 30)
		b2 := seedBatchExpiryMrpStock(t, batches, p, actor, "B2", time.Date(2029, 1, 31, 0, 0, 0, 0, time.UTC), 10000, 50)
		enq := &fakeEnqueuer{}
		h := command.NewReserveOrderStockHandler(&fakeUoW{}, batches, newFakeMovementRepo(), &fakeReservationLedger{}, stockrequesttest.NewFakeRepository(), enq, policytest.Default(), fixedClock, testNewMovementID)
		return h, b1, b2, enq, command.ReserveLine{ProductID: p.ID(), UnitSalePaise: 9500}, p.TenantID()
	}
	t.Run("the earlier batch printed below the rate is skipped", func(t *testing.T) {
		t.Parallel()
		h, b1, b2, _, line, tid := setup(t)
		line.Quantity = 40
		res, err := h.Handle(t.Context(), command.ReserveOrderStockCommand{RequestID: uuid.New(), TenantID: tid, OrderID: uuid.NewString(), ActorMembershipID: newMembershipID(t), Lines: []command.ReserveLine{line}})
		require.NoError(t, err)
		require.True(t, res.Reserved)
		require.Zero(t, b1.QuantityReserved(), "a ₹90 pack is never sold at ₹95")
		require.Equal(t, int64(40), b2.QuantityReserved())
	})
	t.Run("stock only a lower MRP covers is a shortfall", func(t *testing.T) {
		t.Parallel()
		h, b1, b2, enq, line, tid := setup(t)
		line.Quantity = 60
		res, err := h.Handle(t.Context(), command.ReserveOrderStockCommand{RequestID: uuid.New(), TenantID: tid, OrderID: uuid.NewString(), ActorMembershipID: newMembershipID(t), Lines: []command.ReserveLine{line}})
		require.NoError(t, err)
		require.False(t, res.Reserved)
		require.Len(t, res.Shortfalls, 1)
		require.Equal(t, int64(50), res.Shortfalls[0].AvailableQuantity, "only B2's units may go out at ₹95")
		require.Zero(t, b1.QuantityReserved())
		require.Zero(t, b2.QuantityReserved())
		require.Len(t, enq.events, 1)
	})
	t.Run("at or below the lower MRP, FEFO takes the earlier batch", func(t *testing.T) {
		t.Parallel()
		h, b1, b2, _, line, tid := setup(t)
		line.Quantity, line.UnitSalePaise = 40, 9000
		res, err := h.Handle(t.Context(), command.ReserveOrderStockCommand{RequestID: uuid.New(), TenantID: tid, OrderID: uuid.NewString(), ActorMembershipID: newMembershipID(t), Lines: []command.ReserveLine{line}})
		require.NoError(t, err)
		require.True(t, res.Reserved)
		require.Equal(t, int64(30), b1.QuantityReserved())
		require.Equal(t, int64(10), b2.QuantityReserved())
	})
}

func TestReserveOrderStock_AlreadyReservedIsNoOp(t *testing.T) {
	t.Parallel()
	uow := &fakeUoW{}
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	enq := &fakeEnqueuer{}
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-RES-2")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 100)
	// a prior delivery decided the request
	requests, requestID := stockrequesttest.NewFakeRepository(), uuid.New()
	orderID := uuid.NewString()
	done, err := stockrequest.NewDone(stockrequest.ID(requestID.String()), p.TenantID(), stockrequest.KindOrderReservation, orderID, []byte(`{}`), actor, fixedNow)
	require.NoError(t, err)
	require.NoError(t, requests.Add(t.Context(), done))

	h := command.NewReserveOrderStockHandler(uow, batches, movements, &fakeReservationLedger{}, requests, enq, policytest.Default(), fixedClock, testNewMovementID)
	res, err := h.Handle(t.Context(), command.ReserveOrderStockCommand{RequestID: requestID,
		TenantID: p.TenantID(), OrderID: orderID, ActorMembershipID: actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 10}},
	})
	require.NoError(t, err)
	require.True(t, res.AlreadyReserved)
	require.False(t, res.Reserved)
	require.Zero(t, b.QuantityReserved())
	require.Equal(t, 0, movements.AddCalls)
}

func TestReserveOrderStock_ShortfallEmitsEventAndReservesNothing(t *testing.T) {
	t.Parallel()
	uow := &fakeUoW{}
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	ledger := &fakeReservationLedger{}
	enq := &fakeEnqueuer{}
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-RES-3")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 10) // only 10 available

	orderID := uuid.NewString()
	h := command.NewReserveOrderStockHandler(uow, batches, movements, ledger, stockrequesttest.NewFakeRepository(), enq, policytest.Default(), fixedClock, testNewMovementID)
	res, err := h.Handle(t.Context(), command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: p.TenantID(), OrderID: orderID, ActorMembershipID: actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 40}},
	})
	require.NoError(t, err)
	require.False(t, res.Reserved)
	require.Len(t, res.Shortfalls, 1)
	require.Equal(t, int64(40), res.Shortfalls[0].RequestedQuantity)
	require.Equal(t, int64(10), res.Shortfalls[0].AvailableQuantity)
	require.Zero(t, b.QuantityReserved(), "nothing reserved on shortfall")
	require.Equal(t, 0, movements.AddCalls)
	// shortfall event emitted for ops/notifications.
	require.Len(t, enq.events, 1)
	failed, ok := enq.events[0].(integrationevents.StockReservationFailedV1)
	require.True(t, ok)
	require.Equal(t, orderID, failed.OrderID.String())
	require.Len(t, failed.Shortfalls, 1)
}

// ----- ReleaseOrderStock -----------------------------------------------------

func TestReleaseOrderStock_ReleasesOutstandingHold(t *testing.T) {
	t.Parallel()
	uow := &fakeUoW{}
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-REL-1")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 100)
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 30, fixedNow, fixedNow)) // hold 30
	ledger := &fakeReservationLedger{outstanding: []stockmovement.OutstandingReservation{
		{BatchID: b.ID(), ProductID: p.ID(), Quantity: 30},
	}}

	h := command.NewReleaseOrderStockHandler(uow, batches, movements, ledger, stockrequesttest.NewFakeRepository(), fixedClock, testNewMovementID)
	res, err := h.Handle(t.Context(), command.ReleaseOrderStockCommand{
		TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor, Reason: "order cancelled",
	})
	require.NoError(t, err)
	require.True(t, res.Released)
	require.Equal(t, 1, res.BatchCount)
	require.Zero(t, b.QuantityReserved())
	require.Equal(t, int64(100), b.QuantityOnHand(), "release must not touch on-hand")
	require.Equal(t, 1, countMovements(movements, batch.MovementRelease))
}

func TestReleaseOrderStock_NothingOutstandingIsNoOp(t *testing.T) {
	t.Parallel()
	uow := &fakeUoW{}
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	ledger := &fakeReservationLedger{outstanding: nil}
	actor := newMembershipID(t)

	h := command.NewReleaseOrderStockHandler(uow, batches, movements, ledger, stockrequesttest.NewFakeRepository(), fixedClock, testNewMovementID)
	res, err := h.Handle(t.Context(), command.ReleaseOrderStockCommand{
		TenantID: newTenantID(t), OrderID: uuid.NewString(), ActorMembershipID: actor, Reason: "x",
	})
	require.NoError(t, err)
	require.False(t, res.Released)
	require.Equal(t, 0, movements.AddCalls)
}

// ----- ShipOrderStock -------------------------------------------------------

func TestShipOrderStock_ShipsAndReleasesHold(t *testing.T) {
	t.Parallel()
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-CON-1")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 100)
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 40, fixedNow, fixedNow)) // hold 40
	ledger := &fakeReservationLedger{outstanding: []stockmovement.OutstandingReservation{
		{BatchID: b.ID(), ProductID: p.ID(), Quantity: 40},
	}}

	h := command.NewShipOrderStockHandler(batches, movements, ledger, policytest.Default(), fixedClock, testNewMovementID)
	res, err := h.Handle(t.Context(), command.ShipOrderStockCommand{
		TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor,
		Expected: []command.ProductQuantity{{ProductID: p.ID().String(), Quantity: 40}},
	})
	require.NoError(t, err)
	require.Equal(t, 1, res.BatchCount)
	require.Equal(t, int64(60), b.QuantityOnHand(), "shipped 40 of 100")
	require.Zero(t, b.QuantityReserved(), "hold released on shipment")
	require.Equal(t, 1, countMovements(movements, batch.MovementRelease))
	require.Equal(t, 1, countMovements(movements, batch.MovementOutbound))
}

// Review G2g Q8/M8: goods leave only for what was ordered. The hold read under the locks must
// EQUAL the confirmed quantity per product: less and more are refused and nothing moves.
func TestShipOrderStock_TheHoldMustEqualTheConfirmedQuantityPerProduct(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		held      int64
		confirmed int64
		wantErr   bool
	}{
		{"exact", 40, 40, false},
		{"short: held less than confirmed", 30, 40, true},
		{"over: held more than confirmed", 50, 40, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			batches := newFakeBatchRepo()
			movements := newFakeMovementRepo()
			actor := newMembershipID(t)
			p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-EQ-"+c.name[:4])
			b := seedBatchWithStock(t, batches, p, actor, "B1", 100)
			require.NoError(t, b.ApplyMovement(batch.MovementReservation, c.held, fixedNow, fixedNow))
			ledger := &fakeReservationLedger{outstanding: []stockmovement.OutstandingReservation{{BatchID: b.ID(), ProductID: p.ID(), Quantity: c.held}}}

			h := command.NewShipOrderStockHandler(batches, movements, ledger, policytest.Default(), fixedClock, testNewMovementID)
			_, err := h.Handle(t.Context(), command.ShipOrderStockCommand{
				TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor,
				Expected: []command.ProductQuantity{{ProductID: p.ID().String(), Quantity: c.confirmed}},
			})
			if c.wantErr {
				require.ErrorIs(t, err, command.ErrOrderStockMismatch)
				require.Equal(t, int64(100), b.QuantityOnHand(), "nothing shipped")
				require.Equal(t, c.held, b.QuantityReserved(), "the hold is untouched")
				require.Equal(t, 0, movements.AddCalls)
				return
			}
			require.NoError(t, err)
			require.Equal(t, int64(60), b.QuantityOnHand())
		})
	}
}

// A hold on a product the order did not confirm is a mismatch too, as is a missing expectation.
func TestShipOrderStock_AHoldOnAnotherProductOrNoExpectationIsRefused(t *testing.T) {
	t.Parallel()
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-EQ-OTHER")
	b := seedBatchWithStock(t, batches, p, actor, "B1", 100)
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 10, fixedNow, fixedNow))
	ledger := &fakeReservationLedger{outstanding: []stockmovement.OutstandingReservation{{BatchID: b.ID(), ProductID: p.ID(), Quantity: 10}}}
	h := command.NewShipOrderStockHandler(batches, movements, ledger, policytest.Default(), fixedClock, testNewMovementID)

	_, err := h.Handle(t.Context(), command.ShipOrderStockCommand{
		TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor,
		Expected: []command.ProductQuantity{{ProductID: "another-product", Quantity: 10}},
	})
	require.ErrorIs(t, err, command.ErrOrderStockMismatch)

	_, err = h.Handle(t.Context(), command.ShipOrderStockCommand{TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor})
	require.ErrorIs(t, err, command.ErrOrderStockMismatch)
	require.Equal(t, 0, movements.AddCalls)
}

func TestShipOrderStock_NothingHeldIsRefused(t *testing.T) {
	t.Parallel()
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	ledger := &fakeReservationLedger{outstanding: nil}
	actor := newMembershipID(t)

	h := command.NewShipOrderStockHandler(batches, movements, ledger, policytest.Default(), fixedClock, testNewMovementID)
	res, err := h.Handle(t.Context(), command.ShipOrderStockCommand{
		TenantID: newTenantID(t), OrderID: uuid.NewString(), ActorMembershipID: actor,
		Expected: []command.ProductQuantity{{ProductID: "some-product", Quantity: 1}},
	})
	require.ErrorIs(t, err, command.ErrOrderStockNotHeld, "goods never leave without a deduction")
	require.Zero(t, res.BatchCount)
	require.Equal(t, 0, movements.AddCalls)
}

// Review B1: printed 2026-11, stop 0, and it is 05:00 IST on 1 December. The business
// day is the market's (no company can move it), so November stock is past its printed
// expiry: a shortfall, nothing reserved.
func TestReserveOrderStock_AtFiveAMIST_OnTheFirstOfTheNextMonth_PrintedExpiryIsPast(t *testing.T) {
	t.Parallel()
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-B1")
	b := seedBatchExpiryStock(t, batches, p, actor, "NOV", time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), 10)

	pol := commercepolicy.Default()
	pol.Expiry.StopMonthsBefore = 0
	now := time.Date(2026, 11, 30, 23, 30, 0, 0, time.UTC) // 05:00 IST on 1 Dec
	h := command.NewReserveOrderStockHandler(&fakeUoW{}, batches, movements, &fakeReservationLedger{}, stockrequesttest.NewFakeRepository(), &fakeEnqueuer{}, policytest.With(pol), func() time.Time { return now }, testNewMovementID)
	res, err := h.Handle(t.Context(), command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 10}},
	})
	require.NoError(t, err)
	require.False(t, res.Reserved)
	require.Len(t, res.Shortfalls, 1)
	require.Zero(t, b.QuantityReserved())
}

// Review B2: units reserved while the batch was sellable cannot ship once its printed
// month is over: the shipment refuses (ErrExpired), the whole transaction changes nothing.
func TestShipOrderStock_RefusesToShipUnitsOfABatchThatHasSinceExpired(t *testing.T) {
	t.Parallel()
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-B2")
	b := seedBatchExpiryStock(t, batches, p, actor, "JAN27", time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC), 10)
	orderID := uuid.NewString()
	reserve := command.NewReserveOrderStockHandler(&fakeUoW{}, batches, movements, &fakeReservationLedger{}, stockrequesttest.NewFakeRepository(), &fakeEnqueuer{}, policytest.Default(), fixedClock, testNewMovementID)
	res, err := reserve.Handle(t.Context(), command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: p.TenantID(), OrderID: orderID, ActorMembershipID: actor, Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 10}},
	})
	require.NoError(t, err)
	require.True(t, res.Reserved)

	later := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	ledger := &fakeReservationLedger{outstanding: []stockmovement.OutstandingReservation{{BatchID: b.ID(), ProductID: p.ID(), Quantity: 10}}}
	consume := command.NewShipOrderStockHandler(batches, movements, ledger, policytest.Default(), func() time.Time { return later }, testNewMovementID)
	_, err = consume.Handle(t.Context(), command.ShipOrderStockCommand{TenantID: p.TenantID(), OrderID: orderID, ActorMembershipID: actor, Expected: []command.ProductQuantity{{ProductID: p.ID().String(), Quantity: 10}}})
	require.ErrorIs(t, err, batch.ErrExpired)
	require.Equal(t, int64(10), b.QuantityOnHand(), "nothing shipped")
}

// Review L2: the shipment is judged on the company BUSINESS day, not the UTC date. At 20:00 UTC on
// 31 January it is already 1 February at the market offset (+05:30): a batch printed 2027-01 is
// past its printed expiry, so its reserved units cannot ship. Judged on the UTC date the shipment
// would go out for another five and a half hours.
func TestShipOrderStock_IsJudgedOnTheBusinessDayNotTheUTCDate(t *testing.T) {
	t.Parallel()
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-L2")
	b := seedBatchExpiryStock(t, batches, p, actor, "JAN27", time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC), 10)
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 10, fixedNow, fixedNow))

	now := time.Date(2027, 1, 31, 20, 0, 0, 0, time.UTC) // 01:30 IST on 1 February
	ledger := &fakeReservationLedger{outstanding: []stockmovement.OutstandingReservation{{BatchID: b.ID(), ProductID: p.ID(), Quantity: 10}}}
	consume := command.NewShipOrderStockHandler(batches, movements, ledger, policytest.Default(), func() time.Time { return now }, testNewMovementID)
	_, err := consume.Handle(t.Context(), command.ShipOrderStockCommand{TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor, Expected: []command.ProductQuantity{{ProductID: p.ID().String(), Quantity: 10}}})
	require.ErrorIs(t, err, batch.ErrExpired)
	require.Equal(t, int64(10), b.QuantityOnHand(), "nothing shipped")
}

// Review S6: the plan was made on one business day and the transaction runs after midnight:
// a batch whose cut-off passed in between is refused inside the transaction, nothing reserved.
func TestReserveOrderStock_RechecksSellabilityInsideTheTransaction(t *testing.T) {
	t.Parallel()
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-S6")
	b := seedBatchExpiryStock(t, batches, p, actor, "MAY", time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC), 10)

	pol := commercepolicy.Default()
	pol.Expiry.StopMonthsBefore = 0
	clocks := []time.Time{time.Date(2026, 5, 31, 12, 0, 0, 0, time.UTC), time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)} // plan, then the transaction
	var calls int
	clock := func() time.Time {
		c := clocks[min(calls, len(clocks)-1)]
		calls++
		return c
	}
	h := command.NewReserveOrderStockHandler(&fakeUoW{}, batches, movements, &fakeReservationLedger{}, stockrequesttest.NewFakeRepository(), &fakeEnqueuer{}, policytest.With(pol), clock, testNewMovementID)
	_, err := h.Handle(t.Context(), command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 10}},
	})
	require.ErrorIs(t, err, batch.ErrExpired)
	require.Zero(t, b.QuantityReserved())
}

// PBI-94: nothing ships inside the no-sale window. The default rule stops sales one month before the printed month:
// at 24 May a May batch is not past its printed expiry, yet its held units cannot leave.
func TestShipOrderStock_RefusesABatchInsideTheNoSaleWindow(t *testing.T) {
	t.Parallel()
	batches := newFakeBatchRepo()
	movements := newFakeMovementRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, newFakeProductRepo(), newTenantID(t), actor, "SKU-WINDOW")
	b := seedBatchExpiryStock(t, batches, p, actor, "MAY", time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC), 10)
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 10, fixedNow, fixedNow))
	ledger := &fakeReservationLedger{outstanding: []stockmovement.OutstandingReservation{{BatchID: b.ID(), ProductID: p.ID(), Quantity: 10}}}
	ship := command.NewShipOrderStockHandler(batches, movements, ledger, policytest.Default(), fixedClock, testNewMovementID)

	_, err := ship.Handle(t.Context(), command.ShipOrderStockCommand{TenantID: p.TenantID(), OrderID: uuid.NewString(), ActorMembershipID: actor, Expected: []command.ProductQuantity{{ProductID: p.ID().String(), Quantity: 10}}})

	require.ErrorIs(t, err, batch.ErrExpired)
	require.Equal(t, int64(10), b.QuantityOnHand(), "nothing shipped")
}

func TestReserveOrderStock_ABlockedBatchIsNotHeld(t *testing.T) {
	t.Parallel()
	r := newReserveRig(t)
	b := seedBatchWithStock(t, r.batches, r.product, r.actor, "B1", 30)
	require.NoError(t, b.Block(r.actor, "recall", fixedNow))

	res, err := r.handler.Handle(t.Context(), r.command(r.product, 5))

	require.NoError(t, err)
	require.False(t, res.Reserved)
	require.Len(t, res.Shortfalls, 1)
	require.Zero(t, res.Shortfalls[0].AvailableQuantity)
}

// A composed reason is cut to the column's characters, never inside one (PostgreSQL refuses the
// half, and the release that carries it would be retried until dead-lettered).
func TestTruncateReason_CutsByCharacters(t *testing.T) {
	t.Parallel()
	got := command.TruncateReason("x" + strings.Repeat("é", stockmovement.ReasonMaxLength))
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != stockmovement.ReasonMaxLength {
		t.Fatalf("got %d characters, valid=%v", utf8.RuneCountInString(got), utf8.ValidString(got))
	}
}
