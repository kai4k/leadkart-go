package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect/receipteffecttest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// reopenRig is one order whose token is a receipt, the confirm, the return to quotation and Inventory's answer.
type reopenRig struct {
	orders  *ordertest.FakeRepository
	events  *fakeEnqueuer
	tid     tenant.ID
	orderID order.ID
	by      membership.ID
	token   order.TokenRef
}

func newReopenRig(t *testing.T) *reopenRig {
	t.Helper()
	r := &reopenRig{orders: ordertest.NewFakeRepository(), events: &fakeEnqueuer{}, tid: tenant.ID(uuid.NewString()), by: membership.ID(uuid.NewString())}
	o, err := order.New(order.NewInput{NumberSeq: 1, ID: oID(), TenantID: r.tid, ApprovedQuotationID: qID(),
		CustomerLeadID: quotation.CustomerLeadID(uuid.NewString()), ConfirmedItems: []quotation.LineItem{{ProductID: uuid.NewString(), SKU: "S", Quantity: 1,
			UnitMrpPaise: 100_000, ListRatePaise: 100_000, UnitSalePaise: 100_000, HSN: "30049099"}},
		CreatedByMembershipID: r.by, Now: now(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within})
	require.NoError(t, err)
	require.NoError(t, r.orders.Add(t.Context(), o))
	r.orderID = o.ID()
	r.token = r.takeToken(t)
	return r
}

// takeToken gives the waiting order a fresh receipt token.
func (r *reopenRig) takeToken(t *testing.T) order.TokenRef {
	t.Helper()
	ref := order.TokenRef{Kind: order.TokenReceipt, ID: uuid.NewString()}
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(o *order.Order) (bool, error) {
		return true, o.RecordToken(ref, r.by, now())
	}))
	return ref
}

func (r *reopenRig) confirm(t *testing.T) error {
	t.Helper()
	_, err := confirmWithoutCredit(fakeUoW{}, r.orders, r.events).Handle(t.Context(), command.ConfirmOrderCommand{
		TenantID: r.tid, OrderID: r.orderID, ConfirmedByMembership: r.by})
	return err
}

func (r *reopenRig) order(t *testing.T) *order.Order {
	t.Helper()
	o, err := r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	return o
}

// reopen is the order's step of a cancel of the receipt ref names, the person taking the order back to quotation (the
// production path, [command.ApplyReceiptCancelHandler]); it reports whether the order went back.
func (r *reopenRig) reopen(t *testing.T, ref order.TokenRef) bool {
	t.Helper()
	before := r.order(t).State()
	require.NoError(t, command.NewApplyReceiptCancelHandler(fakeUoW{}, r.orders, receipteffecttest.NewFakeRepository(), &fakeMoneyLock{}, fixedFacts{}, now,
		uuid.NewString).Handle(t.Context(), command.ApplyReceiptCancelCommand{TenantID: r.tid, OrderID: r.orderID, ReceiptID: receipt.ID(ref.ID),
		Reason: "cheque bounced", By: r.by, ForOrder: receipt.ForOrder{Choice: receipt.OrderBackToQuotation}}))
	return before != order.StateQuotationApproved && r.order(t).State() == order.StateQuotationApproved
}

func (r *reopenRig) released(t *testing.T, releaseID string) {
	t.Helper()
	require.NoError(t, command.NewStockReleasedHandler(r.orders).Handle(t.Context(), command.StockReleasedCommand{
		TenantID: r.tid, OrderID: r.orderID, ReleaseRequestID: releaseID}))
}

// confirmedEvents is every orders.order_confirmed.v1 the confirms enqueued.
func (r *reopenRig) confirmedEvents() []integrationevents.OrderConfirmedV1 {
	var out []integrationevents.OrderConfirmedV1
	for _, e := range r.events.events {
		if c, ok := e.(integrationevents.OrderConfirmedV1); ok {
			out = append(out, c)
		}
	}
	return out
}

// Apply credit plan 2 T8: a confirmed order sent back to quotation waits for Inventory to release its stock. A confirm is
// refused (order.ErrStockReleasePending) until the answer of that very release arrives; a stale answer changes nothing.
// The reconfirm reserves under a new request id, and a confirm again (idempotent) keeps the order's request.
func TestReturnToQuotation_ConfirmWaitsForTheStockRelease(t *testing.T) {
	t.Parallel()
	r := newReopenRig(t)
	require.NoError(t, r.confirm(t))
	require.NoError(t, r.confirm(t), "a confirm again is idempotent")
	first := r.confirmedEvents()
	require.Len(t, first, 2)
	require.NotEmpty(t, first[0].ReservationRequestID, "the confirm mints its reservation request")
	require.Equal(t, first[0].ReservationRequestID, first[1].ReservationRequestID, "a confirm again asks the same reservation")

	require.False(t, r.reopen(t, order.TokenRef{Kind: order.TokenReceipt, ID: uuid.NewString()}), "another token leaves it alone")
	require.True(t, r.reopen(t, r.token))
	o := r.order(t)
	require.Equal(t, order.StateQuotationApproved, o.State())
	releaseID, since := o.StockReleasePending()
	require.NotEmpty(t, releaseID)
	require.Equal(t, now(), *since)
	var reopened []order.ReopenedEvent
	for _, e := range r.orders.DrainedEvents {
		if ev, ok := e.(order.ReopenedEvent); ok {
			reopened = append(reopened, ev)
		}
	}
	require.Len(t, reopened, 1)
	require.Equal(t, first[0].ReservationRequestID, reopened[0].ReservationRequestID, "the reopen voids the confirm's reservation")
	require.Equal(t, releaseID, reopened[0].ReleaseRequestID)

	r.takeToken(t)
	require.ErrorIs(t, r.confirm(t), order.ErrStockReleasePending)
	require.Equal(t, order.StateTokenPaid, r.order(t).State())

	r.released(t, uuid.NewString()) // a stale answer
	require.ErrorIs(t, r.confirm(t), order.ErrStockReleasePending, "a stale answer leaves the order waiting")

	r.released(t, releaseID)
	r.released(t, releaseID) // redelivered
	pending, _ := r.order(t).StockReleasePending()
	require.Empty(t, pending)
	require.NoError(t, r.confirm(t))
	all := r.confirmedEvents()
	require.Len(t, all, 3)
	require.NotEmpty(t, all[2].ReservationRequestID)
	require.NotEqual(t, first[0].ReservationRequestID, all[2].ReservationRequestID, "the reconfirm reserves under a new request")
	require.Equal(t, all[2].ReservationRequestID, r.order(t).ReservationRequestID())
}

// AC3b fix wave 2 (F2): "Try again" of a stalled stock release asks Inventory again under the same release request, the
// reopen as the first ask made it, the stall clock restarted; with no release waiting, nothing is pending.
func TestResendStockRelease(t *testing.T) {
	t.Parallel()
	r := newReopenRig(t)
	resend := command.NewResendStockReleaseHandler(r.orders, now)
	cmd := command.ResendStockReleaseCommand{TenantID: r.tid, OrderID: r.orderID}
	require.ErrorIs(t, resend.Handle(t.Context(), cmd), command.ErrNothingPending, "no release waits")

	require.NoError(t, r.confirm(t))
	require.True(t, r.reopen(t, r.token))
	releaseID, _ := r.order(t).StockReleasePending()
	first := r.orders.DrainedEvents
	r.orders.DrainedEvents = nil

	require.NoError(t, resend.Handle(t.Context(), cmd))
	require.Len(t, r.orders.DrainedEvents, 1)
	require.Equal(t, first[len(first)-1], r.orders.DrainedEvents[0], "the same request, as it was asked")
	again, _ := r.order(t).StockReleasePending()
	require.Equal(t, releaseID, again)

	r.released(t, releaseID)
	r.orders.DrainedEvents = nil
	require.ErrorIs(t, resend.Handle(t.Context(), cmd), command.ErrNothingPending, "answered: nothing is pending")
	require.Empty(t, r.orders.DrainedEvents)
	require.ErrorIs(t, resend.Handle(t.Context(), command.ResendStockReleaseCommand{TenantID: r.tid, OrderID: order.ID(uuid.NewString())}), order.ErrNotFound)
}
