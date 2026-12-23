//go:build integration

package hosttest

import (
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
)

// outboxActFor returns the (act_operator_id, act_reason) of every outbox row
// whose event_type contains eventFragment.
func OutboxActFor(t *testing.T, f HTTPFixture, eventFragment string) [][2]string {
	t.Helper()
	var out [][2]string
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, f.Pool) {
		if strings.Contains(row.Message.Metadata.Get(messaging.HeaderEventType), eventFragment) {
			out = append(out, [2]string{
				row.Message.Metadata.Get(messaging.HeaderActOperatorID),
				row.Message.Metadata.Get(messaging.HeaderActReason),
			})
		}
	}
	return out
}
