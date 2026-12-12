//go:build integration

// arch-test:parallel-safe — fresh tenants and persons on the shared pgtest container, RLS isolation.
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().
//
// SQL-CONTRACT COVERAGE (design 4.5): the members-with-roles read answers only the asked company's
// members under RLS, narrows to the ids asked, and fails closed on a malformed tenant id; the
// ranked-holder reader never answers another company's member.

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestIdentityReaders_UnderRLS(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	tnA, tnB := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()

	seed := func(tn tenant.ID, first string) membership.ID {
		t.Helper()
		base := newPerson(t, "ir-"+ids.NewV7().String()+"@example.test")
		p := person.UnmarshalFromDB(person.Snapshot{ID: base.ID(), Email: base.Email(), FirstName: first, LastName: "Reader", IsActive: true, CreatedAt: testNow})
		require.NoError(t, persons.Add(t.Context(), p))
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn, membership.ID(""), testNow)
		require.NoError(t, err)
		require.NoError(t, members.Add(tenancy.WithID(t.Context(), tenancy.ID(tn.String())), m))
		return m.ID()
	}
	a1, a2, b1 := seed(tnA, "Asha"), seed(tnA, "Om"), seed(tnB, "Eve")

	rolesRead := adapters.NewMemberRolesPG(pool, tx)
	got, err := rolesRead.ListMembersWithRoles(t.Context(), tnA, nil, true)
	require.NoError(t, err)
	var gotIDs []membership.ID
	for _, m := range got {
		gotIDs = append(gotIDs, m.ID)
		require.Empty(t, m.Roles, "no role assigned: the handler ranks that 99")
	}
	require.ElementsMatch(t, []membership.ID{a1, a2}, gotIDs, "all of company A and nothing of company B")

	narrow, err := rolesRead.ListMembersWithRoles(t.Context(), tnA, []membership.ID{a1, b1}, false)
	require.NoError(t, err)
	require.Len(t, narrow, 1, "an id of another company is not answered")
	require.Equal(t, a1, narrow[0].ID)
	require.Equal(t, "Asha Reader", narrow[0].FirstName+" "+narrow[0].LastName)

	people, err := query.NewTargetPeopleHandler(rolesRead).Handle(t.Context(), query.TargetPeopleQuery{TenantID: tnA, All: true})
	require.NoError(t, err)
	require.Len(t, people, 2)
	for _, p := range people {
		require.Equal(t, 99, p.Rank)
	}

	_, err = rolesRead.ListMembersWithRoles(t.Context(), tenant.ID("not-a-uuid"), nil, true)
	require.Error(t, err)

	holders := adapters.NewPermissionHolderReader(pool, tx)
	ranked, err := holders.ActiveHoldersWithRank(t.Context(), tnA, []string{permission.IdentityPermissions.Users.Update})
	require.NoError(t, err)
	for _, h := range ranked {
		require.NotEqual(t, b1, h.ID, "another company's member never holds in this one")
	}
}
