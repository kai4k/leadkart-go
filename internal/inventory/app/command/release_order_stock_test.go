package command_test

import (
	"context"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement/stockmovementtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest/stockrequesttest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
	"github.com/stretchr/testify/require"
	"testing"
)

// movementLedger is the outstanding hold of an order as the stock movement ledger sums it: reservations less releases
// and shipments, per batch (the adapter's ListOutstandingReservationsForOrder over the fake's rows).
type movementLedger struct {
	movements *stockmovementtest.FakeRepository
}

func (l movementLedger) ListOutstandingReservationsForOrder(_ context.Context, _ tenancy.ID, orderRef string) ([]stockmovement.OutstandingReservation, error) {
	held := map[batch.ID]*stockmovement.OutstandingReservation{}
	for _, m := range l.movements.Movements {
		if ref := m.SourceReference(); ref == nil || *ref != orderRef {
			continue
		}
		o, ok := held[m.BatchID()]
		if !ok {
			o = &stockmovement.OutstandingReservation{BatchID: m.BatchID(), ProductID: m.ProductID()}
			held[m.BatchID()] = o
		}
		switch m.Type() {
		case batch.MovementReservation:
			o.Quantity += m.Quantity()
		case batch.MovementRelease: // as the adapter: a shipment releases, then goes outbound
			o.Quantity -= m.Quantity()
		}
	}
	var out []stockmovement.OutstandingReservation
	for _, o := range held {
		if o.Quantity > 0 {
			out = append(out, *o)
		}
	}
	return out, nil
}

var _ command.ReservationLedger = movementLedger{}

// orderStock is one product with one batch of 100 units, the reserve and the reopen's release over the same fakes.
type orderStock struct {
	tid       tenancy.ID
	actor     memberid.ID
	orderID   uuid.UUID
	product   *product.Product
	batch     *batch.Batch
	movements *stockmovementtest.FakeRepository
	requests  *stockrequesttest.FakeRepository
	outbox    *fakeEnqueuer
	reserve   command.ReserveOrderStockHandler
	release   command.ReleaseReopenedOrderStockHandler
	cancel    command.ReleaseOrderStockHandler
}

func newOrderStock(t *testing.T) *orderStock {
	t.Helper()
	s := &orderStock{actor: newMembershipID(t), orderID: uuid.New(), movements: newFakeMovementRepo(), requests: stockrequesttest.NewFakeRepository(), outbox: &fakeEnqueuer{}}
	batches := newFakeBatchRepo()
	s.tid = newTenantID(t)
	s.product = seedProduct(t, newFakeProductRepo(), s.tid, s.actor, "SKU-REOPEN")
	s.batch = seedBatchWithStock(t, batches, s.product, s.actor, "B1", 100)
	ledger := movementLedger{movements: s.movements}
	s.reserve = command.NewReserveOrderStockHandler(&fakeUoW{}, batches, s.movements, ledger, s.requests, s.outbox, policytest.Default(), fixedClock, testNewMovementID)
	s.release = command.NewReleaseReopenedOrderStockHandler(&inlineTenantUoW{}, s.requests, batches, s.movements, ledger, s.outbox, fixedClock, testNewMovementID)
	s.cancel = command.NewReleaseOrderStockHandler(&fakeUoW{}, batches, s.movements, ledger, s.requests, fixedClock, testNewMovementID)
	return s
}

func (s *orderStock) reserveUnder(t *testing.T, requestID uuid.UUID) command.ReserveOrderStockResult {
	t.Helper()
	res, err := s.reserve.Handle(t.Context(), command.ReserveOrderStockCommand{
		TenantID: s.tid, OrderID: s.orderID.String(), RequestID: requestID, ActorMembershipID: s.actor,
		Lines: []command.ReserveLine{{ProductID: s.product.ID(), Quantity: 10}},
	})
	require.NoError(t, err)
	return res
}

func (s *orderStock) reopen(t *testing.T, releaseID, reservationID uuid.UUID) {
	t.Helper()
	require.NoError(t, s.release.Handle(t.Context(), command.ReleaseReopenedOrderStockCommand{
		TenantID: s.tid, OrderID: s.orderID, ReleaseRequestID: releaseID, ReservationRequestID: reservationID, Actor: s.actor,
	}))
}

func (s *orderStock) decided(t *testing.T, id uuid.UUID) *stockrequest.Request {
	t.Helper()
	r, err := s.requests.GetByID(t.Context(), s.tid, stockrequest.ID(id.String()))
	require.NoError(t, err)
	return r
}

func (s *orderStock) answers() []integrationevents.OrderStockReleasedV1 {
	var out []integrationevents.OrderStockReleasedV1
	for _, e := range s.outbox.events {
		if a, ok := e.(integrationevents.OrderStockReleasedV1); ok {
			out = append(out, a)
		}
	}
	return out
}

// Apply credit plan 2 T8: the reserve is decided once per request id, in the request ledger (a done order_reservation
// row written in the reserve's transaction): a redelivered confirm reserves nothing again, and the reconfirm of an order
// sent back to quotation (a new request id) reserves again once the release drained the first hold.
func TestReserveOrderStock_KeyedByRequestID(t *testing.T) {
	t.Parallel()
	s := newOrderStock(t)
	r1, r2 := uuid.New(), uuid.New()

	require.True(t, s.reserveUnder(t, r1).Reserved)
	row := s.decided(t, r1)
	require.Equal(t, stockrequest.KindOrderReservation, row.Kind())
	require.Equal(t, stockrequest.OutcomeDone, row.Outcome())
	require.Equal(t, s.orderID.String(), row.SourceID())
	require.EqualValues(t, 10, s.batch.QuantityReserved())

	again := s.reserveUnder(t, r1)
	require.True(t, again.AlreadyReserved, "a redelivered confirm")
	require.False(t, again.Reserved)
	require.Equal(t, 1, countMovements(s.movements, batch.MovementReservation))
	require.EqualValues(t, 10, s.batch.QuantityReserved())

	s.reopen(t, uuid.New(), r1)
	require.Zero(t, s.batch.QuantityReserved())
	require.True(t, s.reserveUnder(t, r2).Reserved, "the reconfirm's request")
	require.Equal(t, 2, countMovements(s.movements, batch.MovementReservation))
	require.EqualValues(t, 10, s.batch.QuantityReserved())

	_, err := s.reserve.Handle(t.Context(), command.ReserveOrderStockCommand{TenantID: s.tid, OrderID: s.orderID.String(), ActorMembershipID: s.actor,
		Lines: []command.ReserveLine{{ProductID: s.product.ID(), Quantity: 1}}})
	require.ErrorIs(t, err, batch.ErrInvalid, "a reserve names its request")
}

// The release of a reopen is decided once per release request id (a done order_release row): a redelivery releases
// nothing again and answers again with the same answer.
func TestReleaseOnReopen_OncePerRequest(t *testing.T) {
	t.Parallel()
	s := newOrderStock(t)
	r1, l1 := uuid.New(), uuid.New()
	require.True(t, s.reserveUnder(t, r1).Reserved)

	s.reopen(t, l1, r1)
	require.Zero(t, s.batch.QuantityReserved())
	require.Equal(t, 1, countMovements(s.movements, batch.MovementRelease))
	release := s.decided(t, l1)
	require.Equal(t, stockrequest.KindOrderRelease, release.Kind())
	require.Equal(t, stockrequest.OutcomeDone, release.Outcome())
	require.Equal(t, stockrequest.OutcomeDone, s.decided(t, r1).Outcome(), "a reservation that ran is not voided")

	s.reopen(t, l1, r1) // redelivered
	require.Equal(t, 1, countMovements(s.movements, batch.MovementRelease), "one release movement set")
	got := s.answers()
	require.Len(t, got, 2, "the reply is answered again")
	require.Equal(t, got[0], got[1], "with the same answer")
	require.Equal(t, integrationevents.OrderStockReleasedV1{OrderID: s.orderID, ReleaseRequestID: l1, BatchCount: 1,
		TenantIDClaim: uuid.MustParse(s.tid.String()), OccurredAtUTC: fixedNow.UTC()}, got[0])
}

// F6: the reopen's release and the confirm's reserve reach different handlers with no order between them. A release
// handled first voids the reserve it names (an order_reservation row refused order_reopened, in the release's
// transaction), so the late reserve of that request holds nothing; the reconfirm's new request reserves once.
func TestReleaseOnReopen_BeforeTheReserveVoidsIt(t *testing.T) {
	t.Parallel()
	s := newOrderStock(t)
	r1, l1, r2 := uuid.New(), uuid.New(), uuid.New()

	s.reopen(t, l1, r1)
	voided := s.decided(t, r1)
	require.Equal(t, stockrequest.KindOrderReservation, voided.Kind())
	require.Equal(t, stockrequest.OutcomeRefused, voided.Outcome())
	require.Equal(t, stockrequest.ReasonOrderReopened, voided.Reason())
	require.Equal(t, 0, s.answers()[0].BatchCount, "nothing was held")

	late := s.reserveUnder(t, r1)
	require.True(t, late.Voided, "the late reserve finds its request voided")
	require.False(t, late.Reserved)
	require.Zero(t, s.batch.QuantityReserved(), "nothing held")
	require.Zero(t, countMovements(s.movements, batch.MovementReservation))

	require.True(t, s.reserveUnder(t, r2).Reserved)
	require.True(t, s.reserveUnder(t, r2).AlreadyReserved)
	require.EqualValues(t, 10, s.batch.QuantityReserved(), "reserved once")
}

// A reopen of an order confirmed without a reservation request (none to void) only releases.
func TestReleaseOnReopen_WithoutAReservationOnlyReleases(t *testing.T) {
	t.Parallel()
	s := newOrderStock(t)
	r1 := uuid.New()
	require.True(t, s.reserveUnder(t, r1).Reserved)
	s.reopen(t, uuid.New(), uuid.Nil)
	require.Zero(t, s.batch.QuantityReserved())
	require.Len(t, s.requests.Requests, 2, "the reservation and the release")
}

// A cancel handled before the confirm's reserve voids it, so the late reserve holds nothing.
func TestReleaseOnCancel_BeforeTheReserveVoidsIt(t *testing.T) {
	t.Parallel()
	s := newOrderStock(t)
	r1 := uuid.New()

	_, err := s.cancel.Handle(t.Context(), command.ReleaseOrderStockCommand{TenantID: s.tid, OrderID: s.orderID.String(),
		ReservationRequestID: r1, ActorMembershipID: s.actor, Reason: "changed their mind"})
	require.NoError(t, err)

	late := s.reserveUnder(t, r1)
	require.True(t, late.Voided)
	require.Zero(t, s.batch.QuantityReserved())
}

// PBI-94: "release and pick another batch". A new reservation request for an order that still holds stock replaces the
// hold: the order never holds twice what it ordered.
func TestReserveOrderStock_ANewRequestReplacesTheHold(t *testing.T) {
	t.Parallel()
	s := newOrderStock(t)
	require.True(t, s.reserveUnder(t, uuid.New()).Reserved)

	require.True(t, s.reserveUnder(t, uuid.New()).Reserved)

	require.EqualValues(t, 10, s.batch.QuantityReserved())
	require.Equal(t, 1, countMovements(s.movements, batch.MovementRelease))
}
