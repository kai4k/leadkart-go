//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP uses context.WithTimeout(90s) internally; the
//   janitor's writes are bounded by the recorder's own timeout.
//
// arch-test:no-synctest — two janitors race on a real Postgres; the store reads a test clock.

package host_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// Production lane Task 12: with sessions in Postgres, two api replicas run two janitors over one table.
// An expired session is ended once and leaves one identity.impersonation_ended.v1, reason expired,
// whichever janitor gets it; the row is kept, ended.
func TestImpersonationStorePG_ExpiredSessionEndsOnceAcrossTwoJanitors(t *testing.T) {
	t.Parallel()
	pool := hosttest.StartWiredPostgresForHTTP(t)
	at := identitytest.NewClock(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	janitorOf := func() *host.ImpersonationJanitor {
		tx := pg.NewTransactor(pool)
		store := adapters.NewImpersonationStorePG(pool, tx, at.Now)
		return host.NewImpersonationJanitor(store,
			command.NewImpersonationEnder(tx, store, adapters.NewOutboxEnqueuer(), at.Now),
			slog.New(slog.DiscardHandler))
	}
	one, two := janitorOf(), janitorOf()

	opener := adapters.NewImpersonationStorePG(pool, pg.NewTransactor(pool), at.Now)
	sess, err := impersonation.NewSession("0190a000-0000-7000-8000-0000000001f1", "0190a000-0000-7000-8000-0000000000f1", "0190a000-0000-7000-8000-0000000000f2",
		"two janitors ticket 9301", 10*time.Minute, at.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := opener.Add(t.Context(), sess.WithOperatorSuperUser(true)); err != nil {
		t.Fatalf("Add: %v", err)
	}
	at.Advance(11 * time.Minute)

	for range 3 { // ticks race, and later ticks find nothing more to end
		var wg sync.WaitGroup
		wg.Go(func() { host.TickJanitor(t.Context(), one) })
		wg.Go(func() { host.TickJanitor(t.Context(), two) })
		wg.Wait()
	}

	ended := hosttest.ImpersonationEndEvents(t, pool, sess.ID())
	if len(ended) != 1 || ended[0]["end_reason"] != string(impersonation.EndExpired) || ended[0]["operator_is_super_user"] != true {
		t.Fatalf("end events = %+v, want one, reason expired, flagged Super Admin", ended)
	}
	if left, err := opener.ListExpired(t.Context()); err != nil || len(left) != 0 {
		t.Fatalf("expired sessions left open = %v, %v; want none", left, err)
	}
}

// failingEnds is an outbox that refuses every event.
type failingEnds struct{}

func (failingEnds) EnqueueInTx(context.Context, ...integrationevents.Event) error {
	return errors.New("outbox down")
}

// Review sec1 I3: a session is ended and its end event written in one transaction: when the event
// cannot be written the session stays live (the gate keeps refusing the dead operator's token and the
// next end retries), never ended without its event.
func TestImpersonationEnder_NoEndEventNoEnd(t *testing.T) {
	t.Parallel()
	pool := hosttest.StartWiredPostgresForHTTP(t)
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
	if _, err := command.NewImpersonationEnder(tx, store, failingEnds{}, at.Now).End(t.Context(), sess.ID(), impersonation.EndStampRotated); err == nil {
		t.Fatal("an end whose event was refused answered success")
	}
	if _, err := store.GetByID(t.Context(), sess.ID()); err != nil {
		t.Fatalf("the session ended without its end event: %v", err)
	}
	ended, err := command.NewImpersonationEnder(tx, store, adapters.NewOutboxEnqueuer(), at.Now).End(t.Context(), sess.ID(), impersonation.EndStampRotated)
	if err != nil || !ended {
		t.Fatalf("the retry = %v, %v; want ended", ended, err)
	}
	if got := hosttest.ImpersonationEndEvents(t, pool, sess.ID()); len(got) != 1 || got[0]["end_reason"] != string(impersonation.EndStampRotated) {
		t.Fatalf("end events = %+v, want one, stamp_rotated", got)
	}
}

// Review sec1 I3: an END whose event is refused rolls back whole in Postgres: the session stays open,
// with no trail, and nothing puts it back by hand.
func TestImpersonationEnd_NoEndEventStaysOpen(t *testing.T) {
	t.Parallel()
	pool := hosttest.StartWiredPostgresForHTTP(t)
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
	if _, err := end.Handle(t.Context(), command.EndImpersonationSessionCommand{OperatorID: sess.OperatorID(), SessionID: sess.ID()}); err == nil {
		t.Fatal("an END whose event was refused answered success")
	}
	if _, err := store.GetByID(t.Context(), sess.ID()); err != nil {
		t.Fatalf("the session ended without its end event: %v", err)
	}
	if got := hosttest.ImpersonationEndEvents(t, pool, sess.ID()); len(got) != 0 {
		t.Fatalf("end events = %+v, want none", got)
	}
}
