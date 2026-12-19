package command_test

import (
	"context"
	"math"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment/paymenttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
)

// liveTokens answers every token live: the confirms that use it hold no token money that went away.
type liveTokens struct{}

func (liveTokens) LiveTokenPaise(context.Context, tenant.ID, order.TokenRef) (int64, error) {
	return math.MaxInt64, nil
}

// bookTokens answers a token's liveness from fake books, the rule IsOrderTokenLive reads on real ones: a receipt not
// cancelled and still earmarked to its order (pending, held or applied); a cheque line's full payment that no
// cheque_return of the same cheque and presentation reverses.
type bookTokens struct {
	receipts *receipttest.FakeRepository
	payments *paymenttest.FakeRepository
}

func (b bookTokens) LiveTokenPaise(_ context.Context, _ tenant.ID, ref order.TokenRef) (int64, error) {
	if ref.Kind == order.TokenReceipt {
		r, ok := b.receipts.Receipts[receipt.ID(ref.ID)]
		if !ok || r.IsCancelled() || r.Earmark() == receipt.EarmarkReleased || r.Earmark() == receipt.EarmarkNone {
			return 0, nil
		}
		return r.AmountPaise(), nil
	}
	line, ok := b.payments.Store[payment.ID(ref.ID)]
	if !ok || line.Kind() != payment.KindFull || line.ChequeID() == "" {
		return 0, nil
	}
	for _, p := range b.payments.Store {
		if p.Kind() == payment.KindChequeReturn && p.OrderID() == line.OrderID() && p.ChequeID() == line.ChequeID() &&
			p.ChequePresentation() == line.ChequePresentation() {
			return 0, nil
		}
	}
	return line.AmountPaise(), nil
}

// confirmOn is the rig's confirm over its books and payments (no credit limit to speak of), its tokens read from them.
func (r *tokenRig) confirmOn(payments *paymenttest.FakeRepository) command.ConfirmOrderHandler {
	return command.NewConfirmOrderHandler(fakeUoW{}, r.orders, quotationtest.NewFakeRepository(), payments, r.receipts,
		bookTokens{receipts: r.receipts, payments: payments}, &fakeEnqueuer{}, customeraccounttest.NewFakeRepository(),
		customeraccounttest.NewFakeExposure(), creditOn(10_000_000, "block"), now, uuid.NewString)
}

// chequeLine is a cheque line's payment on the rig's order: kind full (a clearance) or cheque_return (its bounce after
// clearance), of presentation 1 of cheque.
func (r *tokenRig) chequeLine(t *testing.T, payments *paymenttest.FakeRepository, kind payment.Kind, cheque string) payment.ID {
	t.Helper()
	p, err := payment.New(payment.NewInput{ID: payment.ID(uuid.NewString()), TenantID: r.tid, OrderID: r.orderID, Kind: kind,
		Method: payment.MethodCheque, AmountPaise: 25_000, ReceivedAt: now(), RecordedAt: now(), RecordedByMembership: r.by,
		ChequeID: cheque, ChequePresentation: 1})
	require.NoError(t, err)
	require.NoError(t, payments.Add(t.Context(), p))
	return p.ID()
}

// A confirm checks, under the customer's money lock, that a token_paid order's token money still stands. The money side
// may have taken it away while the order's own step is still on its way: a token receipt cancelled (the receipt-cancel
// step not run yet), or a cheque line that paid the token returned after clearance (the return step not run yet). The
// confirm then refuses order_token_withdrawn (409) under the lock, writes nothing and enqueues nothing; the order stays
// token_paid until its step runs. A live held token confirms as before.
func TestConfirmOrder_RefusesATokenWhoseMoneyIsGone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, r *cancelRig, payments *paymenttest.FakeRepository)
		gone  bool
	}{
		{"a token receipt cancelled, its order's step not run", func(t *testing.T, r *cancelRig, _ *paymenttest.FakeRepository) {
			id := r.heldToken(t, 30_000)
			require.NoError(t, r.cancelHandler().Handle(t.Context(), r.cancelCmd(id, receipt.OrderBackToQuotation)))
		}, true},
		{"a cheque token returned, its return step not run", func(t *testing.T, r *cancelRig, payments *paymenttest.FakeRepository) {
			cheque := uuid.NewString()
			line := r.chequeLine(t, payments, payment.KindFull, cheque)
			r.step(t, func(o *order.Order) error {
				return o.RecordToken(order.TokenRef{Kind: order.TokenChequePayment, ID: line.String()}, r.by, now())
			})
			r.chequeLine(t, payments, payment.KindChequeReturn, cheque)
		}, true},
		{"a live held token", func(t *testing.T, r *cancelRig, _ *paymenttest.FakeRepository) { r.heldToken(t, 30_000) }, false},
		{"a live cheque token (another cheque returned)", func(t *testing.T, r *cancelRig, payments *paymenttest.FakeRepository) {
			line := r.chequeLine(t, payments, payment.KindFull, uuid.NewString())
			r.step(t, func(o *order.Order) error {
				return o.RecordToken(order.TokenRef{Kind: order.TokenChequePayment, ID: line.String()}, r.by, now())
			})
			r.chequeLine(t, payments, payment.KindChequeReturn, uuid.NewString())
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newCancelRig(t)
			payments := paymenttest.NewFakeRepository()
			c.setup(t, r, payments)
			require.Equal(t, order.StateTokenPaid, r.order(t).State())
			r.tokenRig.money.locked, r.orders.DrainedEvents = nil, nil

			_, err := r.confirmOn(payments).Handle(t.Context(), command.ConfirmOrderCommand{TenantID: r.tid, OrderID: r.orderID, ConfirmedByMembership: r.by})
			if !c.gone {
				require.NoError(t, err)
				require.Equal(t, order.StateConfirmed, r.order(t).State())
				return
			}
			require.ErrorIs(t, err, order.ErrTokenWithdrawn)
			o := r.order(t)
			require.Equal(t, order.StateTokenPaid, o.State(), "the order is unchanged")
			require.Nil(t, o.ConfirmedAt())
			require.Empty(t, o.ReservationRequestID())
			require.Empty(t, r.orders.DrainedEvents, "nothing written")
		})
	}
}
