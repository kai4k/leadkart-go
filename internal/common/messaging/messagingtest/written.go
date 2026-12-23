//go:build integration

package messagingtest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	tsdb "github.com/leadkart/leadkart-go/internal/common/testsupport/db"
)

// RecordWrittenEvents starts a copy of the type of every event committed to the outbox from now on, for
// [WrittenEvents] to count. A test cannot count the outbox itself while a forwarder runs: it deletes each row it
// delivers. The copy is made by a trigger in the transaction that writes the event, so a rolled back write leaves none.
// owner is a connection of the database owner to the test's own database.
func RecordWrittenEvents(ctx context.Context, t testing.TB, owner *pgx.Conn) {
	t.Helper()
	q := tsdb.New(owner)
	for _, create := range []func(context.Context) error{q.CreateWrittenEventsTable, q.CreateWrittenEventsFunction, q.CreateWrittenEventsTrigger} {
		if err := create(ctx); err != nil {
			t.Fatalf("messagingtest: record written events: %v", err)
		}
	}
}

// WrittenEvents counts the events of eventType committed since [RecordWrittenEvents].
func WrittenEvents(ctx context.Context, t testing.TB, owner *pgx.Conn, eventType string) int {
	t.Helper()
	n, err := tsdb.New(owner).CountWrittenEvents(ctx, &eventType)
	if err != nil {
		t.Fatalf("messagingtest: count written events: %v", err)
	}
	return int(n)
}
