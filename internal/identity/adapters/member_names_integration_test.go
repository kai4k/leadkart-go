//go:build integration

//
// SQL-CONTRACT COVERAGE (ADR 0076 V11): the names lookup answers a switched-off and a left member, leaves out an
// id of another company and an unknown id, and returns the display name and the status only.
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().
//
// SQL-CONTRACT COVERAGE (ADR 0076 V11): the names lookup answers a switched-off and a left member, leaves out an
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

func TestMemberNames_StatusOfEachState(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tenants := adapters.NewTenantRepository(pool, tx)
	names := adapters.NewMemberNamesPG(pool, tx)
	tnA, tnB := seedTenant(t, tenants).ID(), seedTenant(t, tenants).ID()
	ctxA := tenancy.WithID(t.Context(), tenancy.ID(tnA.String()))

	seed := func(tn tenant.ID, first, last string, move func(*membership.Membership) error) membership.ID {
		t.Helper()
		base := newPerson(t, "nm-"+ids.NewV7().String()+"@example.test")
		p := person.UnmarshalFromDB(person.Snapshot{ID: base.ID(), Email: base.Email(), FirstName: first, LastName: last,
			IsActive: true, CreatedAt: testNow})
		require.NoError(t, persons.Add(t.Context(), p))
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn, membership.ID(""), testNow)
		require.NoError(t, err)
		if move != nil {
			require.NoError(t, move(m))
		}
		require.NoError(t, members.Add(tenancy.WithID(t.Context(), tenancy.ID(tn.String())), m))
		return m.ID()
	}
	live := seed(tnA, "Asha", "Rao", nil)
	off := seed(tnA, "Om", "Away", func(m *membership.Membership) error { return m.SwitchOff("away", testNow) })
	left := seed(tnA, "Vikram", "Leaver", func(m *membership.Membership) error {
		return m.MarkLeft("left", membership.HandoverPlan{}, testNow)
	})
	foreign := seed(tnB, "Eve", "Elsewhere", nil)
	unknown := membership.ID(ids.NewV7().String())

	got, err := names.NamesOf(ctxA, tnA, []membership.ID{live, off, left, foreign, unknown})
	require.NoError(t, err)
	byID := map[string]query.MemberName{}
	for _, n := range got {
		byID[n.ID] = n
	}
	require.Len(t, byID, 3, "only the three members of this company")
	require.Equal(t, query.MemberName{ID: live.String(), DisplayName: "Asha Rao", Status: "active"}, byID[live.String()])
	require.Equal(t, query.MemberName{ID: left.String(), DisplayName: "Vikram Leaver", Status: "left"}, byID[left.String()])
	require.Equal(t, query.MemberName{ID: off.String(), DisplayName: "Om Away", Status: "inactive"}, byID[off.String()])
}
