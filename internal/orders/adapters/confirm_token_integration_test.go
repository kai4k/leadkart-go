//go:build integration

// arch-test:no-timeout-needed — per-test clone database; every call is bounded by the test's context.
// arch-test:sql-contract — a confirm checks its token money on real Postgres under the customer's money lock: a token
// receipt cancelled, or a cheque line returned after clearance, whose order's step has not run yet, refuses the
// confirm; live token money confirms.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// confirmOrder is the confirm on real books, its token checked through LiveTokenPaise.
func (b moneyBooks) confirmOrder(uow pg.UnitOfWork, o *order.Order) error {
	_, err := command.NewConfirmOrderHandler(uow, adapters.NewOrderRepository(b.pool, b.tx), adapters.NewQuotationRepository(b.pool, b.tx),
		adapters.NewPaymentRepository(b.pool, b.tx), b.receipts(), adapters.NewOrderMoney(b.pool, b.tx), adapters.NewOutboxEnqueuer(), b.accounts(),
		b.accounts(), adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, uuid.NewString).
		Handle(b.ctx, command.ConfirmOrderCommand{TenantID: b.tid, OrderID: o.ID(), ConfirmedByMembership: b.actor})
	return err
}

// chequeToken clears a cheque of 2,000 for the waiting order and has the order take the line as its token, as
// orders.order_paid_by_cheque.v1 does, and returns the cheque.
func (b moneyBooks) chequeToken(lead string, o *order.Order) cheque.ID {
	b.t.Helper()
	id := b.chequeOf(lead, true, 2_000, o)
	require.NoError(b.t, b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: id, By: b.actor}))
	paid, err := adapters.NewPaymentRepository(b.pool, b.tx).ListByOrder(b.ctx, b.tid, o.ID())
	require.NoError(b.t, err)
	require.Len(b.t, paid, 1)
	require.NoError(b.t, command.NewTakeChequeTokenHandler(b.tx, adapters.NewOrderRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx), time.Now).
		Handle(b.ctx, command.TakeChequeTokenCommand{TenantID: b.tid, OrderID: o.ID(), PaymentID: paid[0].ID(), ChequeID: id.String(), Presentation: 1, By: b.actor}))
	return id
}

// A confirm reads, under the customer's money lock, whether a token_paid order's token money still stands (one
// statement: ReceiptTokenLivePaise or ChequeTokenLivePaise). The money side took it away and the order's own step has not
// run yet: a token receipt cancelled (receipt_cancelled.v1 still on its way), or the cheque line that paid the token
// returned after clearance (cheque_payment_returned.v1 still on its way). The confirm refuses order_token_withdrawn,
// the order stays token_paid and no order_confirmed.v1 is written. A live held token, a token receipt the order took
// whose hold is still on its way (pending), and a live cheque line confirm as before.
func TestConfirmOrder_RefusesATokenWhoseMoneyIsGoneOnRealBooks(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(b moneyBooks, lead string) *order.Order
		gone  bool
	}{
		{"a token receipt cancelled, its order's step not run", func(b moneyBooks, lead string) *order.Order {
			o, token := b.heldTokenOn(b.newOrder(lead))
			require.NoError(t, b.cancelReceipt(b.tx).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: b.actor,
				Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: token, Reason: "entered by mistake", Order: receipt.OrderBackToQuotation}))
			return o
		}, true},
		{"a cheque token returned, its return step not run", func(b moneyBooks, lead string) *order.Order {
			o := b.newOrder(lead)
			id := b.chequeToken(lead, o)
			require.NoError(t, command.NewBounceChequeHandler(b.tx, b.accounts(), adapters.NewChequeRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx),
				adapters.NewOrderRepository(b.pool, b.tx), adapters.NewOutboxEnqueuer(), adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, b.newPayID).
				Handle(b.ctx, command.BounceChequeCommand{TenantID: b.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: b.actor}))
			return o
		}, true},
		{"a live held token", func(b moneyBooks, lead string) *order.Order {
			o, _ := b.heldTokenOn(b.newOrder(lead))
			return o
		}, false},
		{"a token receipt taken, its hold not run yet", func(b moneyBooks, lead string) *order.Order {
			o := b.newOrder(lead)
			b.acceptToken(o, b.tokenReceipt(o, 3_000))
			return o
		}, false},
		{"a live cheque token", func(b moneyBooks, lead string) *order.Order {
			o := b.newOrder(lead)
			b.chequeToken(lead, o)
			return o
		}, false},
	} {
		// arch-test:serial — integration: each case writes its own company's books on the shared database
		t.Run(c.name, func(t *testing.T) {
			b := newMoneyBooks(t)
			storeCreditPolicy(t, b.tx, b.tid, 100_000_000)
			lead := uuid.NewString()
			o := c.setup(b, lead)
			require.Equal(t, order.StateTokenPaid, b.reload(o).State())

			err := b.confirmOrder(b.tx, o)
			if !c.gone {
				require.NoError(t, err)
				require.Equal(t, order.StateConfirmed, b.reload(o).State())
				return
			}
			require.ErrorIs(t, err, order.ErrTokenWithdrawn)
			got := b.reload(o)
			require.Equal(t, order.StateTokenPaid, got.State(), "the order is unchanged")
			require.Nil(t, got.ConfirmedAt())
			require.Empty(t, ordersOutboxOf[integrationevents.OrderConfirmedV1](t, b.tid), "nothing written")
		})
	}
}
