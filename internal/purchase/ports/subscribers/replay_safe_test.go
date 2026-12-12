package subscribers_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
)

// X4E-5: the four handlers of Purchase's receipt and return sagas are replay-safe: the document has settled or it
// has not, so a late delivery of a timed-out answer is always right.
func TestStockOutcomeHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.StockOutcomeHandlers(&subscribers.StockOutcomesSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerPurchasedStockReceived, subscribers.HandlerPurchasedStockRefused, subscribers.HandlerStockReturnedToMaker, subscribers.HandlerStockReturnRefused},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "purchase.subscribers.PurchasedStockReceived", subscribers.HandlerPurchasedStockReceived)
	require.Equal(t, "purchase.subscribers.PurchasedStockRefused", subscribers.HandlerPurchasedStockRefused)
	require.Equal(t, "purchase.subscribers.StockReturnedToMaker", subscribers.HandlerStockReturnedToMaker)
	require.Equal(t, "purchase.subscribers.StockReturnRefused", subscribers.HandlerStockReturnRefused)
	require.Empty(t, subscribers.StockOutcomeHandlers(nil))
}
