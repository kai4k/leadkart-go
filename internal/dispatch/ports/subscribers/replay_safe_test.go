package subscribers_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
)

// Review G2c B2: a consignment note created late for an order that was cancelled is a
// pending note on a cancelled order, so the ingest and cancel handlers are never replayed
// automatically. The two saga answers (dispatched, refused) are, and only they: each is
// guarded by the note's state and attempt id, so a replay settles nothing twice.
func TestHandlers_OnlyTheTwoDispatchOutcomesAreReplaySafe(t *testing.T) {
	t.Parallel()
	plain := subscribers.Handlers(&subscribers.OrderPackedIngestor{}, &subscribers.OrderCancelledSubscriber{})
	require.Empty(t, messaging.ReplaySafeHandlerNames(plain))
	require.Len(t, plain, 2)

	outcomes := subscribers.DispatchOutcomeHandlers(newOutcome(consignmentnotetest.NewFakeRepository()))
	all := append(slices.Clone(plain), outcomes...)
	require.ElementsMatch(t,
		[]string{subscribers.HandlerOrderDispatched, subscribers.HandlerOrderDispatchRefused},
		messaging.ReplaySafeHandlerNames(all))
}

// F12: the withdraw is replay-safe once it decides by the note's pack time (a late reopen keeps a newer pack's note).
func TestOrderReopenedHandlers_AreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.OrderReopenedHandlers(&subscribers.OrderReopenedSubscriber{})
	require.Equal(t, []string{subscribers.HandlerWithdrawOnOrderReopened}, messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "dispatch.subscribers.WithdrawOnOrderReopened", subscribers.HandlerWithdrawOnOrderReopened)
	require.Empty(t, subscribers.OrderReopenedHandlers(nil))
}
