package subscribers_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// Review G2c B2: an order-lifecycle handler is replayed automatically only where a late delivery cannot apply a step
// to an order that has moved on. The policy replica stores a newer version only; ConsignmentDelivered no-ops on an
// order already delivered or later (TestConsignmentDelivered_RedeliveryIsANoOp); the cancel settlement (re-review N4)
// is one settlement per order (its key), read under P before any step, so a replayed order_cancelled of a settled
// order does nothing, and one that never settled settles the terminal order. Auto-invoice, consignment-created and
// the held rows wait for a person.
func TestHandlers_OnlyThePolicyReplicaTheDeliveryAndTheCancelSettlementAreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.Handlers(
		&subscribers.AutoInvoiceSubscriber{}, &subscribers.ConsignmentCreatedSubscriber{},
		&subscribers.ConsignmentDeliveredSubscriber{}, &subscribers.CancelCompensationSubscriber{},
		&subscribers.PolicyChangedSubscriber{}, &subscribers.HeldRowsReleasedSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerCancelCompensation, subscribers.HandlerPolicyChanged, subscribers.HandlerPolicyRepublished, subscribers.HandlerConsignmentDelivered},
		messaging.ReplaySafeHandlerNames(handlers))
}

// X4E-3: the three handlers of Orders' dispatch saga are replay-safe: the ledger has decided or nothing has.
func TestDispatchSagaHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.DispatchSagaHandlers(&subscribers.DispatchSagaSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerDispatchRequested, subscribers.HandlerOrderStockShipped, subscribers.HandlerOrderStockShipRefused},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.DispatchRequested", subscribers.HandlerDispatchRequested)
	require.Equal(t, "orders.subscribers.OrderStockShipped", subscribers.HandlerOrderStockShipped)
	require.Equal(t, "orders.subscribers.OrderStockShipRefused", subscribers.HandlerOrderStockShipRefused)
	require.Empty(t, subscribers.DispatchSagaHandlers(nil))
}

// Apply credit plan 2 T2 (F5, F12): both cheque token handlers are replay-safe once the take checks, under the order's
// lock, that the line was not returned; the return reopens only the token that very payment paid.
func TestChequeTokenHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.ChequeTokenHandlers(&subscribers.ChequeTokenSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerTakeChequeToken, subscribers.HandlerReturnChequeToken},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.TakeChequeToken", subscribers.HandlerTakeChequeToken)
	require.Equal(t, "orders.subscribers.ReturnChequeToken", subscribers.HandlerReturnChequeToken)
	require.Empty(t, subscribers.ChequeTokenHandlers(nil))
}

// Apply credit plan 2 T7 (Task 3 review M2): the invoice's money step is replay-safe once the held token's application
// is guarded by the receipt's earmark (only a held receipt is applied, under its row lock), so a dead-lettered
// orders.invoice_issued.v1 replays by itself and the exposure's bounded window closes.
func TestInvoiceReceivableHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.InvoiceReceivableHandlers(&subscribers.InvoiceReceivableSubscriber{})

	require.Equal(t, []string{subscribers.HandlerOpenInvoiceReceivable}, messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.OpenInvoiceReceivable", subscribers.HandlerOpenInvoiceReceivable)
	require.Empty(t, subscribers.InvoiceReceivableHandlers(nil))
}

// Apply credit plan 2 T7: the token saga's three handlers are replay-safe: the order takes only a pending receipt and
// answers accepted again for the ref it holds; the money side holds only a pending receipt, applies only a held one and
// releases only a pending one, each under its row lock.
func TestTokenSagaHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.TokenSagaHandlers(&subscribers.TokenSagaSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerAcceptTokenReceipt, subscribers.HandlerHoldEarmark, subscribers.HandlerReleaseEarmark},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.AcceptTokenReceipt", subscribers.HandlerAcceptTokenReceipt)
	require.Equal(t, "orders.subscribers.HoldEarmark", subscribers.HandlerHoldEarmark)
	require.Equal(t, "orders.subscribers.ReleaseEarmark", subscribers.HandlerReleaseEarmark)
	require.Empty(t, subscribers.TokenSagaHandlers(nil))
}

// F12: the stock-released step is replay-safe: it clears only the release the order still waits for, so a late answer
// is a no-op or the answer the order waits for, and a lost one leaves the order unable to confirm for good.
func TestStockReleasedHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.StockReleasedHandlers(&subscribers.StockReleasedSubscriber{})
	require.Equal(t, []string{subscribers.HandlerStockReleased}, messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.StockReleased", subscribers.HandlerStockReleased)
	require.Empty(t, subscribers.StockReleasedHandlers(nil))
}

// Apply credit plan 2 T9: the order's step of a receipt cancel is replay-safe: its ledger decides (a recorded step is
// never run again), and a late first delivery runs on the order as it is then, recording failed when the order moved on
// or the money changed, never applying a choice the order can no longer take.
func TestReceiptCancelledHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.ReceiptCancelledHandlers(&subscribers.ReceiptCancelledSubscriber{})
	require.Equal(t, []string{subscribers.HandlerApplyReceiptCancel}, messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.ApplyReceiptCancel", subscribers.HandlerApplyReceiptCancel)
	require.Empty(t, subscribers.ReceiptCancelledHandlers(nil))
}

// W1 sales rules: both stock answers are replay-safe: the order takes one only while it awaits the request it names.
func TestStockAnswersHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.StockAnswersHandlers(&subscribers.StockAnswersSubscriber{})
	require.ElementsMatch(t,
		[]string{subscribers.HandlerStockReserved, subscribers.HandlerStockReservationFailed},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.StockReserved", subscribers.HandlerStockReserved)
	require.Equal(t, "orders.subscribers.StockReservationFailed", subscribers.HandlerStockReservationFailed)
	require.Empty(t, subscribers.StockAnswersHandlers(nil))
}
