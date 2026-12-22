//go:build integration

//
// SQL-CONTRACT COVERAGE (ADR 0076 W5): the member picker is bounded IN the statement to the members
// the caller may assign to: a team, a single member, nobody; an id of another company in the bound
// matches nobody; and an unrestricted search is the whole company.
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().
//
// SQL-CONTRACT COVERAGE (ADR 0076 W5): the member picker is bounded IN the statement to the members
// the caller may assign to: a team, a single member, nobody; an id of another company in the bound
// matches nobody; and an unrestricted search is the whole company.

package adapters_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestMemberSearchPG_WithinBoundsTheSearch(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	search := adapters.NewMemberSearchPG(pool, tx)
	tn, other := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()
	marker := "Wn" + ids.NewV7().String()[24:32]

	seed := func(tid tenant.ID, last string) membership.ID {
		t.Helper()
		addr, err := email.New("wi-" + ids.NewV7().String() + "@example.test")
		require.NoError(t, err)
		base := newPerson(t, addr.String())
		p := person.UnmarshalFromDB(person.Snapshot{ID: base.ID(), Email: base.Email(), FirstName: marker, LastName: last,
			IsActive: true, CreatedAt: testNow})
		require.NoError(t, persons.Add(t.Context(), p))
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tid, membership.ID(""), testNow)
		require.NoError(t, err)
		require.NoError(t, members.Add(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), m))
		return m.ID()
	}
	self, mate, stranger := seed(tn, "Self"), seed(tn, "Mate"), seed(tn, "Stranger")
	foreign := seed(other, "Foreign")

	ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.String()))
	names := func(w query.Within) []string {
		t.Helper()
		hits, err := search.SearchCurrentMembers(ctx, tn, marker, 20, w)
		require.NoError(t, err)
		out := make([]string, 0, len(hits))
		for _, h := range hits {
			out = append(out, h.MembershipID)
		}
		return out
	}
	require.ElementsMatch(t, []string{self.String(), mate.String(), stranger.String()}, names(query.Anyone()), "unrestricted: the whole company, and only it")
	require.ElementsMatch(t, []string{self.String(), mate.String()}, names(query.Only([]string{self.String(), mate.String()})), "a team")
	require.ElementsMatch(t, []string{self.String()}, names(query.Only([]string{self.String()})), "the caller alone")
	require.Empty(t, names(query.Only(nil)), "an empty bound is nobody, not everybody")
	require.Empty(t, names(query.Within{}), "the zero bound is nobody")
	require.Empty(t, names(query.Only([]string{foreign.String(), "not-a-uuid"})), "another company's id and a non-id match nobody")
}
