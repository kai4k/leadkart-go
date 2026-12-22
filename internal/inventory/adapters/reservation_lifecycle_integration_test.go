//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a handful
// of short tenant-scoped txs (reserve/release/consume on one batch).

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
)

// reservationRig bundles the wired handlers + repos for a reservation test.
type reservationRig struct {
	ctx       context.Context
	tid       tenant.ID
	actor     membership.ID
	batches   *adapters.BatchRepository
	reserve   command.ReserveOrderStockHandler
	release   command.ReleaseOrderStockHandler
	shipper   command.ShipOrderForDispatchHandler
	reopened  command.ReleaseReopenedOrderStockHandler
	requests  *adapters.StockRequestRepository
	tx        *pg.Transactor
	movements *adapters.StockMovementRepository
	enq       command.OutboxEnqueuer
	policy    command.PolicyReader
	clk       func() time.Time
	newMID    func() stockmovement.ID
}

func newReservationRig(t *testing.T) reservationRig {
	t.Helper()
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	tx := pg.NewTransactor(pool)
	batches := adapters.NewBatchRepository(pool, tx)
	movements := adapters.NewStockMovementRepository(pool, tx)
	enq := adapters.NewOutboxEnqueuer()
	requests := adapters.NewStockRequestRepository(pool, tx)
	clk := func() time.Time { return fixedNow }
	newMID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	return reservationRig{
		ctx:     ctx,
		tid:     tid,
		actor:   membership.ID(ids.NewV7().String()),
		batches: batches,
		// movements satisfies both stockmovement.Repository (writer) and
		// command.ReservationLedger (the outstanding-by-batch reads).
		reserve:   command.NewReserveOrderStockHandler(tx, batches, movements, movements, requests, enq, policytest.Default(), clk, newMID),
		reopened:  command.NewReleaseReopenedOrderStockHandler(tx, requests, batches, movements, movements, enq, clk, newMID),
		release:   command.NewReleaseOrderStockHandler(tx, batches, movements, movements, clk, newMID),
		shipper:   command.NewShipOrderForDispatchHandler(tx, requests, batches, movements, movements, policytest.Default(), enq, clk, newMID),
		requests:  requests,
		tx:        tx,
		movements: movements,
		enq:       enq,
		policy:    policytest.Default(),
		clk:       clk,
		newMID:    newMID,
	}
}

// reserved is what the batch holds reserved now.
func (r reservationRig) reserved(t *testing.T, b *batch.Batch) int64 {
	t.Helper()
	got, err := r.batches.GetByID(r.ctx, r.tid, b.ID())
	require.NoError(t, err)
	return got.QuantityReserved()
}

// ship asks for the shipment the way Orders does, as a dispatch request answered by Inventory, and returns
// the decision the request ledger kept (done, or refused with its reason).
func (r reservationRig) ship(t *testing.T, orderID string, expected ...command.ProductQuantity) *stockrequest.Request {
	t.Helper()
	id := uuid.New()
	require.NoError(t, r.shipper.Handle(r.ctx, command.ShipOrderForDispatchCommand{
		TenantID: r.tid, RequestID: id, OrderID: uuid.MustParse(orderID), ConsignmentNoteID: uuid.New(), Actor: r.actor, Expected: expected,
	}))
	decided, err := r.requests.GetByID(r.ctx, r.tid, stockrequest.ID(id.String()))
	require.NoError(t, err)
	return decided
}

// seedStockedBatch persists a product + a live batch carrying onHand units.
func (r reservationRig) seedStockedBatch(t *testing.T, onHand int64) (*product.Product, *batch.Batch) {
	t.Helper()
	tx := pg.NewTransactor(repoFixture(t))
	products := adapters.NewProductRepository(repoFixture(t), tx)
	batches := adapters.NewBatchRepository(repoFixture(t), tx)
	p, err := product.New(product.ID(ids.NewV7().String()), r.tid, r.actor,
		product.Spec{SKU: "RES-" + ids.NewV7().String()[28:], Name: "Res Drug", DosageForm: "Tablet",
			PackSize: "10", HSNCode: "3004", GSTRateBps: 500}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, products.Add(r.ctx, p))

	b, err := batch.New(batch.ID(ids.NewV7().String()), p.ID(), r.tid, r.actor,
		batch.Spec{BatchNumber: "LOT-" + ids.NewV7().String()[28:],
			ManufactureDate:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			ExpiryDate:       time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC),
			ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1",
			MRPPaise: 25000, PurchasePricePaise: 18000}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, onHand, fixedNow, fixedNow))
	require.NoError(t, batches.Add(r.ctx, b))
	return p, b
}

// TestReservationLifecycle_ReserveReleaseRoundTrip pins the cancel path: reserve
// holds available stock (oversell guard), a redelivery is idempotent, and
// release returns the hold without touching on-hand. A second release no-ops.
func TestReservationLifecycle_ReserveReleaseRoundTrip(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	p, b := rig.seedStockedBatch(t, 100)
	orderID, requestID := uuid.NewString(), uuid.New()

	res, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{
		TenantID: rig.tid, OrderID: orderID, RequestID: requestID, ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 40}},
	})
	require.NoError(t, err)
	require.True(t, res.Reserved)

	got, err := rig.batches.GetByID(rig.ctx, rig.tid, b.ID())
	require.NoError(t, err)
	require.Equal(t, int64(40), got.QuantityReserved())
	require.Equal(t, int64(60), got.AvailableQuantity())
	require.Equal(t, int64(100), got.QuantityOnHand())
	require.False(t, got.CommittedAt().IsZero(), "a reservation commits the batch")
	committedAt := got.CommittedAt()

	// Idempotent re-reserve (the same request redelivered): AlreadyReserved, hold unchanged.
	res2, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{
		TenantID: rig.tid, OrderID: orderID, RequestID: requestID, ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 40}},
	})
	require.NoError(t, err)
	require.True(t, res2.AlreadyReserved)
	got, err = rig.batches.GetByID(rig.ctx, rig.tid, b.ID())
	require.NoError(t, err)
	require.Equal(t, int64(40), got.QuantityReserved())

	// Release on cancel.
	rres, err := rig.release.Handle(rig.ctx, command.ReleaseOrderStockCommand{
		TenantID: rig.tid, OrderID: orderID, ActorMembershipID: rig.actor, Reason: "order cancelled",
	})
	require.NoError(t, err)
	require.True(t, rres.Released)
	require.Equal(t, 1, rres.BatchCount)

	got, err = rig.batches.GetByID(rig.ctx, rig.tid, b.ID())
	require.NoError(t, err)
	require.Zero(t, got.QuantityReserved())
	require.True(t, committedAt.Equal(got.CommittedAt()), "a release does not uncommit it")
	require.Equal(t, int64(100), got.QuantityOnHand())

	// Idempotent release: nothing outstanding → no-op.
	rres2, err := rig.release.Handle(rig.ctx, command.ReleaseOrderStockCommand{
		TenantID: rig.tid, OrderID: orderID, ActorMembershipID: rig.actor, Reason: "order cancelled",
	})
	require.NoError(t, err)
	require.False(t, rres2.Released)
}

// TestReservationLifecycle_ReserveShipShipsStock pins the dispatch path: the shipment
// realises the hold (reserved−q AND on-hand−q). A second shipment of the same order is
// refused, never a second deduction.
func TestReservationLifecycle_ReserveShipShipsStock(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	p, b := rig.seedStockedBatch(t, 100)
	orderID := uuid.NewString()

	_, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: rig.tid, OrderID: orderID, ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 40}},
	})
	require.NoError(t, err)

	require.Equal(t, stockrequest.OutcomeDone, rig.ship(t, orderID, command.ProductQuantity{ProductID: p.ID().String(), Quantity: 40}).Outcome())

	got, err := rig.batches.GetByID(rig.ctx, rig.tid, b.ID())
	require.NoError(t, err)
	require.Equal(t, int64(60), got.QuantityOnHand(), "shipped 40 of 100")
	require.Zero(t, got.QuantityReserved())

	// A second shipment: nothing held → refused, on-hand stable.
	refused := rig.ship(t, orderID, command.ProductQuantity{ProductID: p.ID().String(), Quantity: 40})
	require.Equal(t, stockrequest.OutcomeRefused, refused.Outcome())
	require.Equal(t, stockrequest.ReasonOrderStockNotHeld, refused.Reason())
	got, err = rig.batches.GetByID(rig.ctx, rig.tid, b.ID())
	require.NoError(t, err)
	require.Equal(t, int64(60), got.QuantityOnHand())
}

// TestReservation_OversellGuard pins the headline guarantee: once an order
// reserves stock, a second order cannot reserve the held units — the second
// reservation reports a shortfall and reserves nothing.
func TestReservation_OversellGuard(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	p, b := rig.seedStockedBatch(t, 50)

	first, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: rig.tid, OrderID: uuid.NewString(), ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 40}},
	})
	require.NoError(t, err)
	require.True(t, first.Reserved)

	// Only 10 available now; a second order wanting 20 must fail.
	second, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: rig.tid, OrderID: uuid.NewString(), ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 20}},
	})
	require.NoError(t, err)
	require.False(t, second.Reserved)
	require.Len(t, second.Shortfalls, 1)
	require.Equal(t, int64(20), second.Shortfalls[0].RequestedQuantity)
	require.Equal(t, int64(10), second.Shortfalls[0].AvailableQuantity)

	// The first order's hold is intact; nothing leaked to the second.
	got, err := rig.batches.GetByID(rig.ctx, rig.tid, b.ID())
	require.NoError(t, err)
	require.Equal(t, int64(40), got.QuantityReserved())
	require.Equal(t, int64(10), got.AvailableQuantity())
}

// TestReservationLifecycle_HeldStockExpiryIsAskedOnTheBusinessDay pins the pre-pack
// question Orders asks: an order that holds units on a batch whose printed month
// is over is flagged; once the hold is released or consumed it is not.
func TestReservationLifecycle_HeldStockExpiryIsAskedOnTheBusinessDay(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	movements := adapters.NewStockMovementRepository(repoFixture(t), pg.NewTransactor(repoFixture(t)))
	p, b := rig.seedStockedBatch(t, 20) // expires 31 Jan 2028
	orderID := uuid.NewString()
	_, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: rig.tid, OrderID: orderID, ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 10}},
	})
	require.NoError(t, err)
	lastDay := b.ExpiryDate()
	firstOfNext := lastDay.AddDate(0, 0, 1)

	n, err := movements.CountExpiredBatchesHeldByOrder(rig.ctx, rig.tid, orderID, lastDay)
	require.NoError(t, err)
	require.Zero(t, n, "on the last day of the printed month the batch is not past it")

	n, err = movements.CountExpiredBatchesHeldByOrder(rig.ctx, rig.tid, orderID, firstOfNext)
	require.NoError(t, err)
	require.Equal(t, int64(1), n, "the day after the printed month the held batch is expired")

	n, err = movements.CountExpiredBatchesHeldByOrder(rig.ctx, rig.tid, uuid.NewString(), firstOfNext)
	require.NoError(t, err)
	require.Zero(t, n, "another order holds nothing")

	_, err = rig.release.Handle(rig.ctx, command.ReleaseOrderStockCommand{
		TenantID: rig.tid, OrderID: orderID, ActorMembershipID: rig.actor, Reason: "order cancelled",
	})
	require.NoError(t, err)
	n, err = movements.CountExpiredBatchesHeldByOrder(rig.ctx, rig.tid, orderID, firstOfNext)
	require.NoError(t, err)
	require.Zero(t, n, "a released hold is no longer held")
}

// Apply credit plan 2 T8 (F6), on the real request ledger: the reopen's release decides the confirm's reservation it
// names when nothing has (an order_reservation row refused order_reopened, in the release's transaction), so the late
// reserve of that request holds nothing; the reconfirm's request reserves once; a redelivered reopen releases nothing
// again. The ledger takes both new kinds and the empty answer of a reservation.
func TestReleaseOnReopen_BeforeTheReserveVoidsItOnTheLedger(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	p, b := rig.seedStockedBatch(t, 100)
	orderID, r1, l1, r2 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	reopen := func(release, reservation uuid.UUID) {
		require.NoError(t, rig.reopened.Handle(rig.ctx, command.ReleaseReopenedOrderStockCommand{
			TenantID: rig.tid, OrderID: orderID, ReleaseRequestID: release, ReservationRequestID: reservation, Actor: rig.actor}))
	}
	reserve := func(request uuid.UUID) command.ReserveOrderStockResult {
		res, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: request, TenantID: rig.tid, OrderID: orderID.String(),
			ActorMembershipID: rig.actor, Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 10}}})
		require.NoError(t, err)
		return res
	}
	reserved := func() int64 {
		got, err := rig.batches.GetByID(rig.ctx, rig.tid, b.ID())
		require.NoError(t, err)
		return got.QuantityReserved()
	}

	reopen(l1, r1)
	voided, err := rig.requests.GetByID(rig.ctx, rig.tid, stockrequest.ID(r1.String()))
	require.NoError(t, err)
	require.Equal(t, stockrequest.KindOrderReservation, voided.Kind())
	require.Equal(t, stockrequest.ReasonOrderReopened, voided.Reason())
	release, err := rig.requests.GetByID(rig.ctx, rig.tid, stockrequest.ID(l1.String()))
	require.NoError(t, err)
	require.Equal(t, stockrequest.KindOrderRelease, release.Kind())
	require.JSONEq(t, `{"order_id":"`+orderID.String()+`","release_request_id":"`+l1.String()+`","batch_count":0,"tenant_id":"`+rig.tid.String()+`","occurred_at_utc":"`+fixedNow.UTC().Format(time.RFC3339Nano)+`"}`, string(release.Answer()))

	require.True(t, reserve(r1).Voided, "the late reserve finds its request voided")
	require.Zero(t, reserved())

	require.True(t, reserve(r2).Reserved, "the reconfirm's request")
	require.EqualValues(t, 10, reserved())
	done, err := rig.requests.GetByID(rig.ctx, rig.tid, stockrequest.ID(r2.String()))
	require.NoError(t, err)
	require.Equal(t, stockrequest.OutcomeDone, done.Outcome())
	require.Contains(t, string(done.Answer()), r2.String(), "the held answer, kept to be sent again")

	l2 := uuid.New()
	reopen(l2, r2)
	require.Zero(t, reserved(), "the second reopen releases the reconfirm's hold")
	reopen(l2, r2) // redelivered
	require.Zero(t, reserved())
	ledger, err := adapters.NewStockMovementRepository(repoFixture(t), rig.tx).ListByBatchPage(rig.ctx, rig.tid, b.ID(), stockmovement.PageRequest{PageSize: 50})
	require.NoError(t, err)
	releases := 0
	for _, m := range ledger.Items {
		if m.Type() == batch.MovementRelease {
			releases++
		}
	}
	require.Equal(t, 1, releases, "one release movement set")
}
