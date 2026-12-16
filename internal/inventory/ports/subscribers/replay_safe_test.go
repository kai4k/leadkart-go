package subscribers_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
)

// Review G2c B2, G2d B3: reserve is never replayed automatically (a late reserve on a
// cancelled order holds stock for good), so its dead letters wait for a person; there is no
// consume handler any more (ADR 0086). The release is replayed: cancellation is terminal and a release
// only drains what is still held. The policy replica opts in too (newer version only), and so do the three saga requests: the request ledger
// decides each once, so a late run answers again or decides what nothing had. Apply credit plan 2 T8 (F6, F12): the
// release of an order sent back to quotation is replayed too, once it voids the reserve it names (a late reserve then
// finds its request decided and holds nothing).
func TestHandlers_OnlyThePolicyReplicaTheReleasesTheReleasedRowsAndTheSagaRequestsAreReplaySafe(t *testing.T) {
	t.Parallel()
	handlers := subscribers.Handlers(
		&subscribers.ReserveStockSubscriber{}, &subscribers.ReleaseStockSubscriber{}, &subscribers.PolicyChangedSubscriber{}, &subscribers.HeldRowsReleasedSubscriber{},
		&subscribers.OrderDispatchStartedSubscriber{}, &subscribers.GoodsReceiptRecordedSubscriber{}, &subscribers.DebitNoteRecordedSubscriber{})

	require.ElementsMatch(t,
		[]string{subscribers.HandlerPolicyChanged, subscribers.HandlerPolicyRepublished, subscribers.HandlerReleaseStock, subscribers.HandlerReleaseOnOrderReopened,
			subscribers.HandlerHeldRowsReleased, subscribers.HandlerOrderDispatchStarted, subscribers.HandlerGoodsReceiptRecorded, subscribers.HandlerDebitNoteRecorded},
		messaging.ReplaySafeHandlerNames(handlers))
	require.Equal(t, "inventory.subscribers.ReleaseOnOrderReopened", subscribers.HandlerReleaseOnOrderReopened)
}
