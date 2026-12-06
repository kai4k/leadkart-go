//go:build integration

// arch-test:parallel-safe — fresh tenants and persons on the shared pgtest container, RLS isolation;
// every name carries a per-test marker.
// arch-test:no-timeout-needed — each call is a single statement on t.Context() (bounded by the test
// run's own deadline).

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// C4-2: the directory names the members of ONE company among the people asked, a leaver included, and
// another company's member is absent; the person lookup names anyone and leaves out an unknown id.
func TestActorDirectoryPG_NamesMembersOfOneCompanyAndPersonsAnywhere(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	dir := adapters.NewActorDirectoryPG(pool, tx)
	tnA, tnB := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()

	type seeded struct {
		person person.ID
		member membership.ID
	}
	seed := func(tn tenant.ID, first, last string, active bool) seeded {
		t.Helper()
		base := newPerson(t, "ad-"+ids.NewV7().String()+"@example.test")
		p := person.UnmarshalFromDB(person.Snapshot{ID: base.ID(), Email: base.Email(), FirstName: first, LastName: last,
			PasswordHash: base.PasswordHash(), SecurityStamp: base.SecurityStamp(), IsActive: true, CreatedAt: testNow})
		require.NoError(t, persons.Add(t.Context(), p))
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn, membership.ID(""), testNow)
		require.NoError(t, err)
		if !active {
			require.NoError(t, m.MarkLeft("left", membership.HandoverPlan{}, testNow))
		}
		require.NoError(t, members.Add(tenancy.WithID(t.Context(), tenancy.ID(tn.String())), m))
		return seeded{p.ID(), m.ID()}
	}
	live := seed(tnA, "Asha", "Rao", true)
	left := seed(tnA, "Vikram", "Leaver", false)
	foreign := seed(tnB, "Eve", "Elsewhere", true)
	stranger := person.ID(ids.NewV7().String())

	got, err := dir.InTenant(t.Context(), tnA, []person.ID{live.person, left.person, foreign.person, stranger})
	require.NoError(t, err)
	byPerson := map[person.ID]string{}
	memberOf := map[person.ID]membership.ID{}
	for _, a := range got {
		byPerson[a.PersonID], memberOf[a.PersonID] = a.Name, a.MembershipID
	}
	require.Len(t, byPerson, 2, "the two members of this company only")
	require.Equal(t, "Asha Rao", byPerson[live.person])
	require.Equal(t, live.member, memberOf[live.person])
	require.Equal(t, "Vikram Leaver", byPerson[left.person], "a member who has left keeps their name")

	anywhere, err := dir.Persons(t.Context(), []person.ID{live.person, foreign.person, stranger})
	require.NoError(t, err)
	names := map[person.ID]string{}
	for _, a := range anywhere {
		names[a.PersonID] = a.Name
		require.Empty(t, a.MembershipID, "a person lookup names no membership")
	}
	require.Equal(t, map[person.ID]string{live.person: "Asha Rao", foreign.person: "Eve Elsewhere"}, names)
}
