//go:build integration

// arch-test:no-timeout-needed — the per-test clone database; pgxpool timeouts and
//   the package-level test timeout bound execution.

package adapters_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// SQL-contract: ListActiveForPerson returns the live families of ONE person across every
// company, oldest first (the person-wide revocation cascades walk it).
func TestRefreshTokenFamilyRepository_ListActiveForPerson_CrossesCompaniesAndSkipsRevoked(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
	persons := adapters.NewPersonRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)

	mine := seedFamily(t, persons, tenants, families, "person-list-1")
	seedFamily(t, persons, tenants, families, "person-list-2") // another person
	add := func(secret string) *refreshtoken.Family {
		f, err := refreshtoken.NewFamily(refreshtoken.FamilyID(ids.NewV7().String()), refreshtoken.TokenID(ids.NewV7().String()),
			mine.PersonID(), seedTenant(t, tenants).ID(), "d", hashOf(t, secret), tokenTTL, time.Now().UTC().Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if err := families.Add(t.Context(), f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	elsewhere := add("person-list-3")
	gone := add("person-list-4")
	if err := families.UpdateByID(t.Context(), gone.ID(), func(f *refreshtoken.Family) (bool, error) {
		return true, f.Revoke("test", time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}

	got, err := families.ListActiveForPerson(t.Context(), mine.PersonID())
	if err != nil {
		t.Fatalf("ListActiveForPerson: %v", err)
	}
	if len(got) != 2 || got[0].ID() != mine.ID() || got[1].ID() != elsewhere.ID() {
		t.Fatalf("got %d families, want the person's two live ones across companies, oldest first", len(got))
	}
}
