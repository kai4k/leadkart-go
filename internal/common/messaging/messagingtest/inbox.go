//go:build integration

package messagingtest

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
)

// InboxCountForMessage returns the number of identity.processed_messages
// rows for the supplied (message_id, handler_name) pair. Used by
// idempotent-receiver tests to assert the dedup gate fired exactly once
// even after a redelivery.
func InboxCountForMessage(t testing.TB, pool *pgxpool.Pool, messageID string, handler string) int64 {
	t.Helper()
	id, err := uuid.Parse(messageID)
	if err != nil {
		t.Fatalf("messagingtest.InboxCountForMessage: message id %q: %v", messageID, err)
	}
	n, err := tsdb.New(pool).CountProcessedMessages(t.Context(), tsdb.CountProcessedMessagesParams{MessageID: id, HandlerName: handler})
	if err != nil {
		t.Fatalf("messagingtest.InboxCountForMessage(%s, %s): %v", messageID, handler, err)
	}
	return n
}

// InboxCountForMessageAnyHandler counts the processed_messages rows of the message whichever handler wrote them.
func InboxCountForMessageAnyHandler(t testing.TB, pool *pgxpool.Pool, messageID string) int64 {
	t.Helper()
	id, err := uuid.Parse(messageID)
	if err != nil {
		t.Fatalf("messagingtest.InboxCountForMessageAnyHandler: message id %q: %v", messageID, err)
	}
	n, err := tsdb.New(pool).CountProcessedMessagesByMessage(t.Context(), id)
	if err != nil {
		t.Fatalf("messagingtest.InboxCountForMessageAnyHandler(%s): %v", messageID, err)
	}
	return n
}
