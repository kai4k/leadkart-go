package subscribers_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
)

// A purchase that is confirmed but whose lead never reached the buyer's CRM (the ingest dead-lettered) is healed by
// replaying that dead letter: the ingest is idempotent by the purchase id, so it is replay-safe.
func TestHandlers_TheLeadPurchasedIngestIsReplaySafe(t *testing.T) {
	t.Parallel()
	got := messaging.ReplaySafeHandlerNames(subscribers.Handlers(&subscribers.PurchasedLeadIngestor{}, nil, nil))
	require.Equal(t, []string{subscribers.HandlerIngestLeadPurchased}, got)
}
