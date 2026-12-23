//go:build integration

package hosttest

import (
	"testing"
)

// releasedOnRead polls the cancelled bill until the worker has given its quantities back to the receipts.
func (r PurchaseRig) ReleasedOnRead(t *testing.T, bill string) map[string]any {
	t.Helper()
	var doc map[string]any
	WaitFor(t, "bill "+bill+" to release its receipts", func() bool {
		doc = r.Get(t, "/bills/"+bill)
		c, _ := doc["cancellation"].(map[string]any)
		return c["receipts_released"] == true
	})
	return doc
}
