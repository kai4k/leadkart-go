//go:build integration

// arch-test:no-timeout-needed — shared pgtest server, bounded by the package's go test timeout.

package adapters_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// A dead family loses its whole replaced_by_id chain in one statement; a live family keeps every
// consumed token (reuse detection); the family rows stay (ADR 0079).
func TestRefreshTokenRepository_PurgeDeadTokens(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	now := time.Now().UTC()
	day := 24 * time.Hour

	// chain stores one family rotated at each of ages (days before now), oldest first.
	chain := func(name string, ages ...int) *refreshtoken.Family {
		t.Helper()
		tn := seedTenant(t, tenants)
		p := seedPerson(t, persons, "purge-"+name+"@example.test")
		at := func(age int) time.Time { return now.Add(-time.Duration(age) * day) }
		f, err := refreshtoken.NewFamily(refreshtoken.FamilyID(ids.NewV7().String()),
			refreshtoken.TokenID(ids.NewV7().String()), p.ID(), tn.ID(), "test", hashOf(t, name+"0"), tokenTTL, at(ages[0]))
		if err != nil {
			t.Fatalf("NewFamily: %v", err)
		}
		if err := families.Add(t.Context(), f); err != nil {
			t.Fatalf("Add: %v", err)
		}
		for i, age := range ages[1:] {
			err := families.UpdateByID(t.Context(), f.ID(), func(f *refreshtoken.Family) (bool, error) {
				return true, f.Rotate(hashOf(t, name+string(rune('0'+i))), hashOf(t, name+string(rune('1'+i))),
					refreshtoken.TokenID(ids.NewV7().String()), tokenTTL, at(age))
			})
			if err != nil {
				t.Fatalf("Rotate: %v", err)
			}
		}
		return f
	}
	expired := chain("expired", 60, 50)
	revoked := chain("revoked", 45, 40)
	if err := families.UpdateByID(t.Context(), revoked.ID(), func(f *refreshtoken.Family) (bool, error) {
		return true, f.Revoke("logout", now.Add(-31*day))
	}); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	recent := chain("recent", 40, 30)
	live := chain("live", 50, 40, 28, 16, 4)

	removed, err := families.PurgeDeadTokens(t.Context(), now)
	if err != nil {
		t.Fatalf("PurgeDeadTokens: %v", err)
	}
	if removed != 4 {
		t.Errorf("removed %d token rows, want 4", removed)
	}
	for name, want := range map[*refreshtoken.Family]int{expired: 0, revoked: 0, recent: 2, live: 5} {
		got, err := families.GetByID(t.Context(), name.ID())
		if err != nil {
			t.Fatalf("GetByID after purge: %v", err)
		}
		if len(got.AllTokens()) != want {
			t.Errorf("family %s: %d tokens, want %d", name.ID(), len(got.AllTokens()), want)
		}
		if n, err := families.CountForPerson(t.Context(), name.PersonID()); err != nil || n != 1 {
			t.Errorf("family rows for person: %d, %v; want 1", n, err)
		}
	}
}
