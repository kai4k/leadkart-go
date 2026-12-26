//go:build integration

// arch-test:no-timeout-needed — uses the per-test clone database; pgxpool internal conn
//   timeouts + the package-level test timeout bound execution.
//
// arch-test:no-synctest — real Postgres; the store reads the injected test clock, not the wall.

package adapters_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// impersonationClockStart is far from today so no row of another test's clock counts as live here.
var impersonationClockStart = time.Date(2031, 6, 1, 9, 0, 0, 0, time.UTC)

// SQL-contract: the impersonation store statements round-trip and survive a new instance.
//
// TestImpersonationStore shares one database between its cases, which run one at a time and seed what they read.
func TestImpersonationStore(t *testing.T) {
	t.Parallel()
	repoFixture(t) // holds the database from the first case to the last
	// SQL-contract: the statements honour the store contract the test fake does: the clock is the
	// caller's, the end is one guarded UPDATE (two concurrent ends, one winner), the reads skip ended rows.
	t.Run("HonoursTheStoreContract", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		t.Run("store contract", func(t *testing.T) { // arch-test:serial — one store contract; its cases move one shared clock
			identitytest.ImpersonationStoreContract(t, impersonationClockStart, func(now func() time.Time) impersonation.Store {
				return adapters.NewImpersonationStorePG(pool, pg.NewTransactor(pool), now)
			})
		})
	})
	// SQL-contract: a session is a row, so it outlives the process that opened it: a new store over the
	// same database (a deploy, or another replica) reads it, and ends it.
	t.Run("SurvivesANewStoreInstance", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		at := identitytest.NewClock(impersonationClockStart)
		before := adapters.NewImpersonationStorePG(pool, pg.NewTransactor(pool), at.Now)
		sess, err := impersonation.NewSession(impersonation.ID(ids.NewV7().String()), uuid.NewString(), uuid.NewString(), "deploy survival ticket 7001", time.Hour, at.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := before.Add(t.Context(), sess); err != nil {
			t.Fatalf("Add: %v", err)
		}

		after := adapters.NewImpersonationStorePG(pool, pg.NewTransactor(pool), at.Now)
		got, err := after.GetByID(t.Context(), sess.ID())
		if err != nil || got.ID() != sess.ID() {
			t.Fatalf("a new store reads %v, %v; want the session", got, err)
		}
		listed, err := after.ListByOperator(t.Context(), sess.OperatorID())
		if err != nil || len(listed) != 1 {
			t.Fatalf("a new store lists %v, %v; want the session", listed, err)
		}
		if _, err := after.Remove(t.Context(), sess.ID(), impersonation.EndedByOperator); err != nil {
			t.Fatalf("a new store ends it: %v", err)
		}
		if _, err := before.GetByID(t.Context(), sess.ID()); err == nil {
			t.Fatal("the first store still reads a session the second ended")
		}
	})
	// SQL-contract: a session id that is not a uuid never reaches the uuid column: it is a missing
	// session, not an error (the id comes from a token).
	t.Run("AMalformedIDIsNotFound", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		store := adapters.NewImpersonationStorePG(pool, pg.NewTransactor(pool), time.Now)
		if _, err := store.GetByID(t.Context(), "not-a-uuid"); !errors.Is(err, impersonation.ErrSessionNotFound) {
			t.Fatalf("GetByID(not-a-uuid) = %v, want ErrSessionNotFound", err)
		}
		if _, err := store.Remove(t.Context(), "not-a-uuid", impersonation.EndExpired); !errors.Is(err, impersonation.ErrSessionNotFound) {
			t.Fatalf("Remove(not-a-uuid) = %v, want ErrSessionNotFound", err)
		}
	})
}

// failingEnds is an outbox that refuses every event.
type failingEnds struct{}

func (failingEnds) EnqueueInTx(context.Context, ...integrationevents.Event) error {
	return errors.New("outbox down")
}

// SQL-contract: the store's end joins the caller's transaction and rolls back with it.
//
// Review sec1 I3: a session is ended and its end event written in one transaction: when the event
// cannot be written the session stays live (the gate keeps refusing the dead operator's token and the
// next end retries), never ended without its event.
func TestImpersonationEnder_NoEndEventNoEnd(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	at := identitytest.NewClock(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	tx := pg.NewTransactor(pool)
	store := adapters.NewImpersonationStorePG(pool, tx, at.Now)
	sess, err := impersonation.NewSession("0190a000-0000-7000-8000-0000000001f3", "0190a000-0000-7000-8000-0000000000f3", "0190a000-0000-7000-8000-0000000000f4",
		"outbox down ticket 9302", 10*time.Minute, at.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := command.NewImpersonationEnder(tx, store, failingEnds{}, at.Now).End(t.Context(), string(sess.ID()), impersonation.EndStampRotated); err == nil {
		t.Fatal("an end whose event was refused answered success")
	}
	if _, err := store.GetByID(t.Context(), sess.ID()); err != nil {
		t.Fatalf("the session ended without its end event: %v", err)
	}
	ended, err := command.NewImpersonationEnder(tx, store, adapters.NewOutboxEnqueuer(), at.Now).End(t.Context(), string(sess.ID()), impersonation.EndStampRotated)
	if err != nil || !ended {
		t.Fatalf("the retry = %v, %v; want ended", ended, err)
	}
	if got := impersonationEnds(t, pool, string(sess.ID())); len(got) != 1 || !strings.Contains(got[0], `"end_reason":"`+string(impersonation.EndStampRotated)+`"`) {
		t.Fatalf("end events = %+v, want one, stamp_rotated", got)
	}
}

// SQL-contract: the END command's removal rolls back with its refused event.
//
// Review sec1 I3: an END whose event is refused rolls back whole in Postgres: the session stays open,
// with no trail, and nothing puts it back by hand.
func TestImpersonationEnd_NoEndEventStaysOpen(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	at := identitytest.NewClock(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	tx := pg.NewTransactor(pool)
	store := adapters.NewImpersonationStorePG(pool, tx, at.Now)
	sess, err := impersonation.NewSession("0190a000-0000-7000-8000-0000000001f5", "0190a000-0000-7000-8000-0000000000f5", "0190a000-0000-7000-8000-0000000000f6",
		"outbox down ticket 9303", 10*time.Minute, at.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), sess); err != nil {
		t.Fatalf("Add: %v", err)
	}
	end := command.NewEndImpersonationSessionHandler(store, tx, failingEnds{}, at.Now)
	if _, err := end.Handle(t.Context(), command.EndImpersonationSessionCommand{OperatorID: sess.OperatorID(), SessionID: string(sess.ID())}); err == nil {
		t.Fatal("an END whose event was refused answered success")
	}
	if _, err := store.GetByID(t.Context(), sess.ID()); err != nil {
		t.Fatalf("the session ended without its end event: %v", err)
	}
	if got := impersonationEnds(t, pool, string(sess.ID())); len(got) != 0 {
		t.Fatalf("end events = %+v, want none", got)
	}
}

// impersonationEnds are the outbox rows of the session's end event.
func impersonationEnds(t *testing.T, pool *pgxpool.Pool, sessionID string) []string {
	t.Helper()
	var out []string
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) == "identity.impersonation_ended.v1" && strings.Contains(string(row.Message.Payload), sessionID) {
			out = append(out, string(row.Message.Payload))
		}
	}
	return out
}
