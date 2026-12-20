//go:build integration

// arch-test:raw-sql-reason — installs a throwaway trigger on the outbox that records which events a test actually wrote: a
//   database-side observer, which sqlc has no way to express.

package messagingtest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// RecordWrittenEvents starts a copy of the type of every event committed to the outbox from now on, for
// [WrittenEvents] to count. A test cannot count the outbox itself while a forwarder runs: it deletes each row it
// delivers. The copy is made by a trigger in the transaction that writes the event, so a rolled back write leaves none.
// owner is a connection of the database owner to the test's own database.
func RecordWrittenEvents(ctx context.Context, t testing.TB, owner *pgx.Conn) {
	t.Helper()
	if _, err := owner.Exec(ctx, `CREATE TABLE public.zz_written_events (event_type text);
		CREATE FUNCTION public.zz_note_written_event() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $f$
			BEGIN INSERT INTO public.zz_written_events VALUES (NEW.payload->'metadata'->>'event_type'); RETURN NULL; END $f$;
		CREATE TRIGGER zz_note_written_event AFTER INSERT ON common.outbox FOR EACH ROW EXECUTE FUNCTION public.zz_note_written_event()`); err != nil {
		t.Fatalf("messagingtest: record written events: %v", err)
	}
}

// WrittenEvents counts the events of eventType committed since [RecordWrittenEvents].
func WrittenEvents(ctx context.Context, t testing.TB, owner *pgx.Conn, eventType string) int {
	t.Helper()
	var n int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM public.zz_written_events WHERE event_type = $1`, eventType).Scan(&n); err != nil {
		t.Fatalf("messagingtest: count written events: %v", err)
	}
	return n
}
