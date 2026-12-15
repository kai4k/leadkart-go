package subscribers_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// Review G2c B2: no order-lifecycle handler is replayed automatically. A late
// auto-invoice or consignment step applied to an order that has moved on is wrong; those
// dead letters wait for a person. Only the policy replica, which stores a newer version
// only, opts in.
func TestHandlers_OnlyThePolicyReplicaIsReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.Handlers(
		&subscribers.AutoInvoiceSubscriber{}, &subscribers.ConsignmentCreatedSubscriber{},
		&subscribers.ConsignmentDeliveredSubscriber{}, &subscribers.CancelCompensationSubscriber{},
		&subscribers.PolicyChangedSubscriber{}, &subscribers.HeldRowsReleasedSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerPolicyChanged, subscribers.HandlerPolicyRepublished},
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

// Apply credit plan 2 T3: the invoice's money step is not replay-safe yet (Task 7 adds the held token's application and
// its ordering guard to it).
func TestInvoiceReceivableHandlers_AreNotReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.InvoiceReceivableHandlers(&subscribers.InvoiceReceivableSubscriber{})

	require.Len(t, handlers, 1)
	require.Empty(t, messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "orders.subscribers.OpenInvoiceReceivable", subscribers.HandlerOpenInvoiceReceivable)
	require.Empty(t, subscribers.InvoiceReceivableHandlers(nil))
}
