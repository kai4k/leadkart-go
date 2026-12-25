//go:build integration

// arch-test:no-timeout-needed — the per-test clone database; pgxpool timeouts and
//   the package-level test timeout bound execution.
//
// SQL-CONTRACT COVERAGE (ADR 0062): UpdateByID of a membership, a login and a person locks the row
// before its updateFn reads it, so a second writer queues and builds on the first one's result
// instead of putting back what it read before.

package adapters_test

import (
	"context"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// requireSecondWriterQueues parks first inside its updateFn, starts second, requires second's
// locking read (the sqlc query named lockQuery) to wait on it, then lets both finish.
func requireSecondWriterQueues(t *testing.T, lockQuery string, first func(ctx context.Context, locked func()) error, second func(read func()) error) {
	t.Helper()
	tx := pg.NewTransactor(repoFixture(t))
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free) // a failed assertion must not leave the first writer parked
	holder := make(chan uint32, 1)
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
			ptx, _ := pg.TxFromContext(ctx)
			return first(ctx, func() {
				holder <- ptx.Conn().PgConn().PID()
				<-release
			})
		})
	}()
	pid := <-holder
	secondRead := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() { secondDone <- second(func() { close(secondRead) }) }()
	if err := pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%"+lockQuery+"%", pid, secondRead); err != nil {
		t.Fatalf("the second writer must queue behind the first one's row lock: %v", err)
	}
	free()
	if err := <-firstDone; err != nil {
		t.Fatalf("first writer: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second writer: %v", err)
	}
}

func TestMembershipRepository_UpdateByID_ConcurrentWritersBuildOnEachOther(t *testing.T) {
	t.Parallel()
	_, m := seedLoginOwner(t, "mlock-"+ids.NewV7().String()+"@example.test")
	pool := repoFixture(t)
	members := adapters.NewMembershipRepository(pool, pg.NewTransactor(pool))

	requireSecondWriterQueues(t, "GetMembershipByIDForUpdate",
		func(ctx context.Context, locked func()) error {
			return members.UpdateByID(ctx, m.TenantID(), m.ID(), func(cur *membership.Membership) (bool, error) {
				locked()
				return true, cur.SwitchOff("left the field", testNow)
			})
		},
		func(read func()) error {
			return members.UpdateByID(t.Context(), m.TenantID(), m.ID(), func(cur *membership.Membership) (bool, error) {
				read()
				return true, cur.UpdateProfile("Manager", "", "", testNow)
			})
		})

	got, err := members.GetByID(t.Context(), m.TenantID(), m.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got.Status() == m.Status() || got.Designation() != "Manager" {
		t.Fatalf("status %v designation %q; the profile edit must not put back the old status", got.Status(), got.Designation())
	}
}

func TestLoginRepository_UpdateByID_ConcurrentWritersBuildOnEachOther(t *testing.T) {
	t.Parallel()
	logins, m := seedLoginOwner(t, "llock-"+ids.NewV7().String()+"@example.test")
	newHash, err := person.NewPasswordHash(strongHash)
	if err != nil {
		t.Fatal(err)
	}
	// The login row must be committed first, or the second writer has no row to wait on.
	if err := logins.UpdateByID(t.Context(), login.OwnerOf(m), func(*login.Login) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	stamp := person.NewSecurityStamp(ids.NewV7())

	requireSecondWriterQueues(t, "GetMembershipLoginForUpdate",
		func(ctx context.Context, locked func()) error {
			return logins.UpdateByID(ctx, login.OwnerOf(m), func(l *login.Login) (bool, error) {
				locked()
				return true, l.ChangePassword(newHash, stamp, testNow)
			})
		},
		func(read func()) error {
			return logins.UpdateByID(t.Context(), login.OwnerOf(m), func(*login.Login) (bool, error) {
				read()
				return true, nil // a writer that changes nothing still writes the whole row
			})
		})

	got, err := logins.GetByID(t.Context(), m.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got.PasswordHash().String() != newHash.String() || got.SecurityStamp() != stamp {
		t.Fatal("the second writer put back the password or stamp it replaced")
	}
}

func TestPersonRepository_UpdateByID_ConcurrentWritersBuildOnEachOther(t *testing.T) {
	t.Parallel()
	_, m := seedLoginOwner(t, "plock-"+ids.NewV7().String()+"@example.test")
	pool := repoFixture(t)
	persons := adapters.NewPersonRepository(pool, pg.NewTransactor(pool))

	requireSecondWriterQueues(t, "GetPersonByIDForUpdate",
		func(ctx context.Context, locked func()) error {
			return persons.UpdateByID(ctx, m.PersonID(), func(p *person.Person) (bool, error) {
				locked()
				return true, p.GloballySuspend("fraud report", testNow)
			})
		},
		func(read func()) error {
			return persons.UpdateByID(t.Context(), m.PersonID(), func(p *person.Person) (bool, error) {
				read()
				return true, p.UpdateProfile("Renamed", "Person", testNow)
			})
		})

	got, err := persons.GetByID(t.Context(), m.PersonID())
	if err != nil {
		t.Fatal(err)
	}
	if got.GlobalSuspensionReason() != "fraud report" {
		t.Fatal("the profile edit must not undo the suspension")
	}
}
