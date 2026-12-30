//go:build integration

// arch-test:no-timeout-needed — shares the package's pgtest container; execution
//   is bounded by the pgxpool conn timeouts and the package-level test timeout.

package adapters_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/seedtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// Item 9: revoking a family persists the family state and writes NO token row. A
// family with many token rows (a long-lived session) is revoked once per password
// change, under the person lock, for every family of the person: rewriting every
// row every time was the cost.
func TestRefreshTokenFamilyRepository_Revoke_WritesNoTokenRow(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)

	f := seedFamily(t, persons, tenants, families, "revoke-token-0")
	prev := "revoke-token-0"
	for i := 1; i <= 6; i++ {
		next := "revoke-token-" + string(rune('0'+i))
		if err := families.UpdateByID(t.Context(), f.ID(), func(loaded *refreshtoken.Family) (bool, error) {
			return true, loaded.Rotate(hashOf(t, prev), hashOf(t, next), refreshtoken.TokenID(ids.NewV7().String()), tokenTTL, time.Now().UTC())
		}); err != nil {
			t.Fatalf("rotate %d: %v", i, err)
		}
		prev = next
	}

	xmins := func() map[string]string {
		return seedtest.RefreshTokenXmins(t.Context(), t, pool, f.ID().String())
	}
	before := xmins()
	if len(before) != 7 {
		t.Fatalf("setup: %d token rows, want 7", len(before))
	}

	if err := families.UpdateByID(t.Context(), f.ID(), func(loaded *refreshtoken.Family) (bool, error) {
		return true, loaded.Revoke("password_changed", time.Now().UTC())
	}); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	after := xmins()
	for id, x := range before {
		if after[id] != x {
			t.Fatalf("token row %s was rewritten by the revoke (xmin %s -> %s)", id, x, after[id])
		}
	}
	got, err := families.GetByID(t.Context(), f.ID())
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsRevoked() || got.RevokeReason() != "password_changed" {
		t.Fatalf("family not revoked: revoked=%v reason=%q", got.IsRevoked(), got.RevokeReason())
	}
}

// evictorSpy records, for every eviction, the security stamp a SECOND connection
// reads at that moment: a committed rotation shows the new stamp, a not-yet-committed
// one still shows the old.
type evictorSpy struct {
	mu    sync.Mutex
	read  func(ctx context.Context) (string, error)
	calls []string
	errs  []error
}

func (e *evictorSpy) Invalidate(ctx context.Context, _ person.ID) error {
	stamp, err := e.read(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, stamp)
	e.errs = append(e.errs, err)
	return nil
}

func (e *evictorSpy) snapshot() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.calls...)
}

// A committed write that rotates a login's stamp evicts the person's cached session guard AFTER
// the commit (inside a unit of work too), never when the transaction rolls back, and never for a
// write that leaves the stamp alone (ADR 0079 amendment: the stamp is the login's).
func TestLoginRepository_StampRotation_EvictsAfterTheCommit(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons := adapters.NewPersonRepository(pool, tx)
	tn := seedTenant(t, adapters.NewTenantRepository(pool, tx))
	p := seedPerson(t, persons, "evict-"+ids.NewV7().String()+"@example.test")
	m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), "", testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapters.NewMembershipRepository(pool, tx).Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	ownerConn, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ownerConn.Close(context.WithoutCancel(t.Context())) })
	spy := &evictorSpy{read: func(ctx context.Context) (string, error) {
		row, err := db.New(ownerConn).GetMembershipLogin(ctx, pgconv.PgUUID(uuid.MustParse(m.ID().String())))
		return uuid.UUID(row.SecurityStamp.Bytes).String(), err
	}}
	logins := adapters.NewLoginRepository(pool, tx).WithStampEvictor(spy)
	owner := login.OwnerOf(m)
	storedStamp := func() string {
		s, err := spy.read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// A write that does not touch the stamp (here the login's first) evicts nothing.
	if err := logins.UpdateByID(t.Context(), owner, func(*login.Login) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if n := len(spy.snapshot()); n != 0 {
		t.Fatalf("%d evictions for a write that left the stamp alone", n)
	}
	original := storedStamp()

	// A rotation inside a unit of work that rolls back evicts nothing.
	boom := errors.New("rollback")
	err = tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		if err := logins.UpdateByID(ctx, owner, func(l *login.Login) (bool, error) {
			return true, l.RotateSecurityStamp("test", person.NewSecurityStamp(ids.NewV7()), testNow)
		}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("rollback: %v", err)
	}
	if n := len(spy.snapshot()); n != 0 || storedStamp() != original {
		t.Fatalf("a rolled-back rotation evicted %d times or changed the stamp", n)
	}

	// A rotation inside a unit of work evicts once, after the commit.
	if err := tx.WithinTx(t.Context(), pg.TxScopePlatform, func(ctx context.Context) error {
		if err := logins.UpdateByID(ctx, owner, func(l *login.Login) (bool, error) {
			return true, l.RotateSecurityStamp("test", person.NewSecurityStamp(ids.NewV7()), testNow)
		}); err != nil {
			return err
		}
		if n := len(spy.snapshot()); n != 0 {
			t.Errorf("evicted %d times BEFORE the commit", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	calls := spy.snapshot()
	if len(calls) != 1 || calls[0] == original {
		t.Fatalf("evictions = %v, want exactly one that already saw the committed stamp (original %s)", calls, original)
	}

	// And outside a unit of work (the adapter's own transaction, scoped to the login's tenant).
	if err := logins.UpdateByID(t.Context(), owner, func(l *login.Login) (bool, error) {
		return true, l.RotateSecurityStamp("test", person.NewSecurityStamp(ids.NewV7()), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	calls = spy.snapshot()
	if len(calls) != 2 || calls[1] == calls[0] {
		t.Fatalf("evictions = %v, want a second one that saw the newer stamp", calls)
	}
}
