//go:build integration

// arch-test:no-timeout-needed — every call carries t.Context(); no goroutines.
//
// arch-test:no-synctest — Postgres on the real clock.

package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ownerCount runs a count as the database owner (no row-level security in the way).
func ownerCount(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	ownerDo(t, pool, func(conn *pgx.Conn) error { return conn.QueryRow(t.Context(), sql, args...).Scan(&n) })
	return n
}

// ownerDo runs fn on a connection of the database owner to the fixture's database.
func ownerDo(t *testing.T, pool *pgxpool.Pool, fn func(*pgx.Conn) error) {
	t.Helper()
	dsn, ok := ownerDSNs.Load(pool)
	if !ok {
		t.Fatal("no owner connection recorded for this fixture")
	}
	conn, err := pgx.Connect(t.Context(), dsn.(string))
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	if err := fn(conn); err != nil {
		t.Fatalf("owner statement: %v", err)
	}
}

// countWrittenEvents counts the events of eventType committed to the outbox from now on. The outbox itself cannot be
// counted while a forwarder runs: it deletes each row it delivers. So a trigger copies the type of every row in the
// transaction that writes it, and a rolled back write leaves no copy.
func countWrittenEvents(t *testing.T, pool *pgxpool.Pool, eventType string) func() int {
	t.Helper()
	ownerDo(t, pool, func(conn *pgx.Conn) error {
		_, err := conn.Exec(t.Context(), `CREATE TABLE public.zz_written_events (event_type text);
			CREATE FUNCTION public.zz_note_written_event() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $f$
				BEGIN INSERT INTO public.zz_written_events VALUES (NEW.payload->'metadata'->>'event_type'); RETURN NULL; END $f$;
			CREATE TRIGGER zz_note_written_event AFTER INSERT ON common.outbox FOR EACH ROW EXECUTE FUNCTION public.zz_note_written_event()`)
		return err
	})
	return func() int {
		t.Helper()
		return ownerCount(t, pool, `SELECT count(*) FROM public.zz_written_events WHERE event_type = $1`, eventType)
	}
}
