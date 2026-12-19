package command_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// paidEvents is the orders.order_paid_by_cheque.v1 events the rig's money writers recorded, in order.
func (r *chequeRig) paidEvents() []integrationevents.OrderPaidByChequeV1 {
	var out []integrationevents.OrderPaidByChequeV1
	for _, e := range r.events.events {
		if p, ok := e.(integrationevents.OrderPaidByChequeV1); ok {
			out = append(out, p)
		}
	}
	return out
}

// returnedEvents is the orders.cheque_payment_returned.v1 events the rig's money writers recorded, in order.
func (r *chequeRig) returnedEvents() []integrationevents.ChequePaymentReturnedV1 {
	var out []integrationevents.ChequePaymentReturnedV1
	for _, e := range r.events.events {
		if p, ok := e.(integrationevents.ChequePaymentReturnedV1); ok {
			out = append(out, p)
		}
	}
	return out
}

// take hands a paid event to the order, as its subscriber does.
func (r *chequeRig) take(t *testing.T, e integrationevents.OrderPaidByChequeV1) {
	t.Helper()
	h := command.NewTakeChequeTokenHandler(fakeUoW{}, r.orders, r.payments, r.clock())
	require.NoError(t, h.Handle(t.Context(), command.TakeChequeTokenCommand{
		TenantID: tenant.ID(e.TenantIDClaim.String()), OrderID: order.ID(e.OrderID), PaymentID: payment.ID(e.PaymentID),
		ChequeID: e.ChequeID, Presentation: e.Presentation, By: membership.ID(e.ByMembershipID),
	}))
}

// giveBack hands a returned event to the order, as its subscriber does.
func (r *chequeRig) giveBack(t *testing.T, e integrationevents.ChequePaymentReturnedV1) {
	t.Helper()
	h := command.NewReturnChequeTokenHandler(fakeUoW{}, r.orders, r.payments, r.clock())
	require.NoError(t, h.Handle(t.Context(), command.ReturnChequeTokenCommand{
		TenantID: tenant.ID(e.TenantIDClaim.String()), OrderID: order.ID(e.OrderID), PaymentID: payment.ID(e.PaymentID),
		By: membership.ID(e.ByMembershipID),
	}))
}

// clearedCheque records, deposits and clears a cheque of amount paise to the rig's order and returns it.
func (r *chequeRig) clearedCheque(t *testing.T, number string, amount int64) cheque.ID {
	t.Helper()
	id, err := r.record.Handle(t.Context(), r.newCmd(number, command.AllocationInput{OrderID: r.orderID.String(), AmountPaise: amount}))
	require.NoError(t, err)
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))
	return id
}

func (r *chequeRig) orderState(t *testing.T) order.State {
	t.Helper()
	o, err := r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	return o.State()
}

// The order takes a cleared cheque line as its token in its own transaction: quotation_approved moves to token_paid
// with the payment as its ref; the same event again records nothing; an order past its token is left alone.
func TestTakeChequeToken_AdvancesAQuotationApprovedOrder(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	r.clearedCheque(t, "004601", 25000)
	paid := r.paidEvents()
	require.Len(t, paid, 1)
	require.Equal(t, order.StateQuotationApproved, r.orderState(t), "the money write moves no order")

	before := len(r.orders.DrainedEvents)
	r.take(t, paid[0])
	o, err := r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.NoError(t, err)
	require.Equal(t, order.StateTokenPaid, o.State())
	ref, has := o.TokenRef()
	require.True(t, has)
	require.Equal(t, order.TokenRef{Kind: order.TokenChequePayment, ID: paid[0].PaymentID}, ref)
	require.Len(t, r.orders.DrainedEvents, before+1)

	r.take(t, paid[0])
	require.Len(t, r.orders.DrainedEvents, before+1, "a redelivery records no second event")

	// a confirmed order takes no cheque as its token: a second cheque is a balance payment
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(x *order.Order) (bool, error) {
		return true, x.Confirm(order.ConfirmInput{Actor: r.actor, Now: now(), ReservationRequestID: uuid.NewString()})
	}))
	r.clearedCheque(t, "004602", 10000)
	paid = r.paidEvents()
	require.Len(t, paid, 2)
	before = len(r.orders.DrainedEvents)
	r.take(t, paid[1])
	o, _ = r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.Equal(t, order.StateConfirmed, o.State())
	ref, _ = o.TokenRef()
	require.Equal(t, paid[0].PaymentID, ref.ID, "the token stays the first cheque's")
	require.Len(t, r.orders.DrainedEvents, before, "a no-op")
}

// A cheque that bounces after clearance takes back only the token it paid: a returned line of another cheque leaves
// the order's token alone, the returned token line reopens the order, and the re-presented cheque pays it again.
func TestReturnChequeToken_ReopensOnlyTheTokenItPaid(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	first := r.clearedCheque(t, "004611", 25000)
	r.take(t, r.paidEvents()[0])
	require.Equal(t, order.StateTokenPaid, r.orderState(t))

	// a second cheque clears and bounces: its line is no token, so the order keeps the first cheque's
	second := r.clearedCheque(t, "004612", 5000)
	r.take(t, r.paidEvents()[1])
	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: second, Reason: cheque.ReasonInsufficientFunds, By: r.actor}))
	returned := r.returnedEvents()
	require.Len(t, returned, 1)
	require.Equal(t, r.paidEvents()[1].PaymentID, returned[0].PaymentID, "the event names the cleared payment it takes back")
	require.Equal(t, order.StateTokenPaid, r.orderState(t), "the bounce itself moves no order")
	r.giveBack(t, returned[0])
	require.Equal(t, order.StateTokenPaid, r.orderState(t), "another cheque's return keeps the token")

	// the token cheque bounces: the order waits for its token again
	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: first, Reason: cheque.ReasonInsufficientFunds, By: r.actor}))
	returned = r.returnedEvents()
	require.Len(t, returned, 2)
	r.giveBack(t, returned[1])
	o, _ := r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.Equal(t, order.StateQuotationApproved, o.State())
	_, has := o.TokenRef()
	require.False(t, has)
	r.giveBack(t, returned[1])
	require.Equal(t, order.StateQuotationApproved, r.orderState(t), "a redelivered return changes nothing")

	// re-presented and cleared, the cheque pays the token again (its second presentation's line)
	require.NoError(t, r.represent.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: first}))
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: first}))
	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: first, By: r.actor}))
	paid := r.paidEvents()
	again := paid[len(paid)-1]
	require.Equal(t, 2, again.Presentation)
	r.take(t, again)
	o, _ = r.orders.GetByID(t.Context(), r.tid, r.orderID)
	require.Equal(t, order.StateTokenPaid, o.State())
	ref, _ := o.TokenRef()
	require.Equal(t, again.PaymentID, ref.ID)
}

// The two events reach different handlers with no order between them, so the bounce can be handled first (F5): the
// return finds no ref and does nothing, and the late take sees the cheque_return of the same cheque and presentation
// and does nothing either. The order never sits at token_paid on a returned cheque.
func TestTakeChequeToken_AfterTheReturnIsANoOp(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	id := r.clearedCheque(t, "004621", 25000)
	require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: r.actor}))

	before := len(r.orders.DrainedEvents)
	r.giveBack(t, r.returnedEvents()[0])
	r.take(t, r.paidEvents()[0])
	require.Equal(t, order.StateQuotationApproved, r.orderState(t))
	require.Len(t, r.orders.DrainedEvents, before, "no event")

	// the re-presented cheque's second presentation has no return: the order takes it
	require.NoError(t, r.represent.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.deposit.Handle(t.Context(), command.ChequeDayCommand{TenantID: r.tid, ChequeID: id}))
	require.NoError(t, r.clear.Handle(t.Context(), command.ClearChequeCommand{TenantID: r.tid, ChequeID: id, By: r.actor}))
	r.take(t, r.paidEvents()[1])
	require.Equal(t, order.StateTokenPaid, r.orderState(t))
}

// A cancelled order takes no token: a refusal of the order is a no-op, never an error the router retries.
func TestTakeChequeToken_CancelledOrderIsANoOp(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	r.clearedCheque(t, "004631", 25000)
	require.NoError(t, r.orders.UpdateByID(t.Context(), r.tid, r.orderID, func(x *order.Order) (bool, error) {
		return true, x.Cancel("customer withdrew", "", nil, r.actor, "", now())
	}))
	r.take(t, r.paidEvents()[0])
	require.Equal(t, order.StateCancelled, r.orderState(t))
}

// An order that does not exist is a fault, not a refusal: the error reaches the subscriber (which dead-letters it).
func TestTakeChequeToken_UnknownOrderIsNotFound(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	h := command.NewTakeChequeTokenHandler(fakeUoW{}, r.orders, r.payments, r.clock())
	require.ErrorIs(t, h.Handle(t.Context(), command.TakeChequeTokenCommand{TenantID: r.tid, OrderID: order.ID(uuid.NewString()),
		PaymentID: payment.ID(uuid.NewString()), ChequeID: uuid.NewString(), Presentation: 1, By: r.actor}), order.ErrNotFound)
}

// The token cheque bounces while other cleared cheque money of the order is live: the token moves to the oldest live
// payment (by its time, then id) and the order stays token_paid, with one moved event. Only when no live cheque payment
// is left does the order wait for its token again.
func TestReturnChequeToken_AnotherLivePaymentKeepsTheToken(t *testing.T) {
	t.Parallel()
	r := newChequeRig(t)
	token := r.clearedCheque(t, "004641", 25000)
	r.take(t, r.paidEvents()[0])
	older := r.clearedCheque(t, "004642", 10000) // cleared today
	r.today = r.today.AddDate(0, 0, 1)
	newer := r.clearedCheque(t, "004643", 10000) // cleared the next day
	paid := r.paidEvents()
	require.Len(t, paid, 3)
	olderPay := paid[1].PaymentID
	r.take(t, paid[1])
	r.take(t, paid[2])
	require.Equal(t, order.StateTokenPaid, r.orderState(t))

	bounceAndGiveBack := func(id cheque.ID) {
		t.Helper()
		require.NoError(t, r.bounce.Handle(t.Context(), command.BounceChequeCommand{TenantID: r.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: r.actor}))
		returned := r.returnedEvents()
		before := len(r.orders.DrainedEvents)
		r.giveBack(t, returned[len(returned)-1])
		r.giveBack(t, returned[len(returned)-1]) // a redelivery changes nothing more
		require.LessOrEqual(t, len(r.orders.DrainedEvents), before+1, "one event per fact")
	}
	ref := func() string {
		t.Helper()
		o, err := r.orders.GetByID(t.Context(), r.tid, r.orderID)
		require.NoError(t, err)
		got, has := o.TokenRef()
		if !has {
			return ""
		}
		require.Equal(t, order.TokenChequePayment, got.Kind)
		return got.ID
	}

	drained := len(r.orders.DrainedEvents)
	bounceAndGiveBack(token)
	require.Equal(t, order.StateTokenPaid, r.orderState(t), "the other live cheque money keeps the token")
	require.Equal(t, olderPay, ref(), "the oldest live payment takes the token")
	require.Len(t, r.orders.DrainedEvents, drained+1)
	moved, ok := r.orders.DrainedEvents[drained].(order.TokenMovedEvent)
	require.True(t, ok, "the move is recorded")
	require.Equal(t, olderPay, moved.Token.ID)

	bounceAndGiveBack(newer) // not the token's cheque: nothing moves
	require.Equal(t, olderPay, ref())

	bounceAndGiveBack(older) // the newer one was returned too: no live cheque money is left
	require.Equal(t, order.StateQuotationApproved, r.orderState(t))
	require.Empty(t, ref())
}
