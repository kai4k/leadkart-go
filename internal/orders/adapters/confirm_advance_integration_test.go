//go:build integration

// arch-test:no-timeout-needed — per-test clone database; every call is bounded by the test's context.
// arch-test:sql-contract — on real Postgres: the live token money of an order is what its receipt or cheque line still
// pays, and a credit sale's confirm racing a token receipt queues on the order's row, the token then refused.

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
	"github.com/leadkart/leadkart-go/internal/orders/domain/tokenanswer"
)

func (b moneyBooks) liveTokenPaise(o *order.Order) int64 {
	b.t.Helper()
	ref, ok := b.reload(o).TokenRef()
	require.True(b.t, ok, "the order names its token")
	live, err := adapters.NewOrderMoney(b.pool, b.tx).LiveTokenPaise(b.ctx, b.tid, ref)
	require.NoError(b.t, err)
	return live
}

// The advance gate counts a token at what its money still pays: a receipt its amount until it is cancelled, a cheque
// line its amount until the cheque is returned.
func TestOrderMoney_LiveTokenPaise(t *testing.T) {
	t.Parallel()
	// arch-test:serial — integration: its own company's books on the shared database
	t.Run("a token receipt", func(t *testing.T) {
		b := newMoneyBooks(t)
		storeCreditPolicy(t, b.tx, b.tid, 100_000_000)
		o, token := b.heldTokenOn(b.newOrder(uuid.NewString()))
		require.Equal(t, int64(3_000), b.liveTokenPaise(o))
		require.NoError(t, b.cancelReceipt(b.tx).Handle(b.ctx, command.CancelReceiptCommand{TenantID: b.tid, By: b.actor,
			Author: creditapplication.Author{MembershipID: b.actor}, ReceiptID: token, Reason: "entered by mistake", Order: receipt.OrderBackToQuotation}))
		require.Zero(t, b.liveTokenPaise(o))
	})
	// arch-test:serial — integration: its own company's books on the shared database
	t.Run("a cheque line", func(t *testing.T) {
		b := newMoneyBooks(t)
		storeCreditPolicy(t, b.tx, b.tid, 100_000_000)
		lead := uuid.NewString()
		o := b.newOrder(lead)
		id := b.chequeToken(lead, o)
		require.Equal(t, int64(2_000), b.liveTokenPaise(o))
		require.NoError(t, command.NewBounceChequeHandler(b.tx, b.accounts(), adapters.NewChequeRepository(b.pool, b.tx), adapters.NewPaymentRepository(b.pool, b.tx),
			adapters.NewOrderRepository(b.pool, b.tx), adapters.NewOutboxEnqueuer(), adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, b.newPayID).
			Handle(b.ctx, command.BounceChequeCommand{TenantID: b.tid, ChequeID: id, Reason: cheque.ReasonInsufficientFunds, By: b.actor}))
		require.Zero(t, b.liveTokenPaise(o))
	})
}

// A credit sale confirms from quotation_approved while a token receipt recorded for it is still unanswered: the order's
// answer queues on the order's row behind the confirm, then refuses the token, so the money is released, not lost.
func TestConfirmOrder_CreditSaleAndTokenRaceQueueOnTheOrder(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	storeCreditPolicy(t, b.tx, b.tid, 100_000_000)
	o := b.newOrder(uuid.NewString())
	token := b.tokenReceipt(o, 3_000)
	accept := command.NewAcceptTokenReceiptHandler(b.tx, adapters.NewOrderRepository(b.pool, b.tx), b.receipts(),
		adapters.NewTokenAnswerRepository(b.pool, b.tx), adapters.NewOutboxEnqueuer(), time.Now)

	queued, confirmErr, acceptErr := pair(t, b, "%GetOrderByIDForUpdate%",
		func(uow pg.UnitOfWork) error { return b.confirmOrder(uow, o) },
		func() error {
			return accept.Handle(b.ctx, command.AcceptTokenReceiptCommand{TenantID: b.tid, OrderID: o.ID(), ReceiptID: token, By: b.actor})
		})
	requireQueuedNoDeadlock(t, queued, confirmErr, acceptErr)

	require.Equal(t, order.StateConfirmed, b.reload(o).State())
	answer, err := adapters.NewTokenAnswerRepository(b.pool, b.tx).GetByID(b.ctx, b.tid, tokenanswer.ID(token))
	require.NoError(t, err)
	require.Equal(t, tokenanswer.ReasonOrderNotAwaitingToken, answer.Reason())
	require.NoError(t, command.NewReleaseEarmarkHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), time.Now).
		Handle(b.ctx, command.ReleaseEarmarkCommand{TenantID: b.tid, OrderID: o.ID(), ReceiptID: token, Reason: receipt.ReleaseOrderNotAwaitingToken}))
	require.Equal(t, receipt.EarmarkReleased, b.receiptOf(token).Earmark())
}
