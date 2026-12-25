//go:build integration

// arch-test:no-timeout-needed — shared pgtest server, bounded by the package's go test timeout.

package messaging_test

import (
	"context"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
)

func TestPurgeInbox_KeepsFreshAndDeadLetteredRows(t *testing.T) {
	t.Parallel()
	pool := inboxFixture(t)
	handle := messaging.NewIdempotentReceiver(pool).Wrap("purge-test", func(context.Context, string) error { return nil })
	plain, dead := ids.NewV7().String(), ids.NewV7().String()
	for _, id := range []string{plain, dead} {
		if err := handle(t.Context(), id); err != nil {
			t.Fatalf("seed inbox: %v", err)
		}
	}
	messagingtest.SeedDeadLetterWith(t.Context(), t, pool, "purge-test", "purge-test", dead, "x", time.Now())
	purge := func(at time.Time, wantPlain int64) {
		t.Helper()
		if _, err := messaging.PurgeInbox(t.Context(), pool, at); err != nil {
			t.Fatalf("PurgeInbox: %v", err)
		}
		if n := messagingtest.InboxCountForMessage(t, pool, plain, "purge-test"); n != wantPlain {
			t.Errorf("plain rows = %d, want %d", n, wantPlain)
		}
		if n := messagingtest.InboxCountForMessage(t, pool, dead, "purge-test"); n != 1 {
			t.Errorf("dead-lettered rows = %d, want 1", n)
		}
	}

	purge(time.Now(), 1)
	purge(time.Now().Add(messaging.InboxRetention+time.Hour), 0)
}
