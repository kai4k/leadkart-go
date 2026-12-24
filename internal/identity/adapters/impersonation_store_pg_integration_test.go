//go:build integration

// arch-test:no-timeout-needed — uses the per-test clone database; pgxpool internal conn
//   timeouts + the package-level test timeout bound execution.
//
// arch-test:no-synctest — real Postgres; the store reads the injected test clock, not the wall.

package adapters_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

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
		sess, err := impersonation.NewSession(ids.NewV7().String(), uuid.NewString(), uuid.NewString(), "deploy survival ticket 7001", time.Hour, at.Now())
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
