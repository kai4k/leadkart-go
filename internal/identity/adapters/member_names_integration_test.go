//go:build integration

// arch-test:parallel-safe — fresh tenants and persons on the shared pgtest container, RLS isolation.
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().
//
// SQL-CONTRACT COVERAGE (ADR 0076 V11): the names lookup answers an inactive member, leaves out an
// id of another company and an unknown id, and returns the display name and the status only.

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
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestMemberNamesPG_InactiveResolveForeignAndUnknownAreAbsent(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	names := adapters.NewMemberNamesPG(pool, tx)
	tnA, tnB := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()
	ctxA := tenancy.WithID(t.Context(), tenancy.ID(tnA.String()))

	seed := func(tn tenant.ID, first, last string, active bool) membership.ID {
		t.Helper()
		base := newPerson(t, "nm-"+ids.NewV7().String()+"@example.test")
		p := person.UnmarshalFromDB(person.Snapshot{ID: base.ID(), Email: base.Email(), FirstName: first, LastName: last,
			PasswordHash: base.PasswordHash(), SecurityStamp: base.SecurityStamp(), IsActive: true, CreatedAt: testNow})
		require.NoError(t, persons.Add(t.Context(), p))
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn, membership.ID(""), testNow)
		require.NoError(t, err)
		if !active {
			require.NoError(t, m.MarkLeft("left", membership.HandoverPlan{}, testNow))
		}
		require.NoError(t, members.Add(tenancy.WithID(t.Context(), tenancy.ID(tn.String())), m))
		return m.ID()
	}
	live := seed(tnA, "Asha", "Rao", true)
	left := seed(tnA, "Vikram", "Leaver", false)
	foreign := seed(tnB, "Eve", "Elsewhere", true)
	unknown := membership.ID(ids.NewV7().String())

	got, err := names.NamesOf(ctxA, tnA, []membership.ID{live, left, foreign, unknown})
	require.NoError(t, err)
	byID := map[string]query.MemberName{}
	for _, n := range got {
		byID[n.ID] = n
	}
	require.Len(t, byID, 2, "only the two members of this company")
	require.Equal(t, query.MemberName{ID: live.String(), DisplayName: "Asha Rao", IsActive: true}, byID[live.String()])
	require.Equal(t, query.MemberName{ID: left.String(), DisplayName: "Vikram Leaver", IsActive: false}, byID[left.String()])
}
