//go:build integration

//
// SQL-CONTRACT COVERAGE (ADR 0076 5.1): the filtered members listing narrows by direct reports,
// by no manager or an inactive manager, and by role, combined with AND and with the status; it
// keeps the keyset order, and a filter naming another company's member matches nobody.
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().
//
// SQL-CONTRACT COVERAGE (ADR 0076 5.1): the filtered members listing narrows by direct reports,
// by no manager or an inactive manager, and by role, combined with AND and with the status; it
// keeps the keyset order, and a filter naming another company's member matches nobody.

package adapters_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// TestMembersFiltered shares one database between its cases, which run one at a time and seed what they read.
func TestMembersFiltered(t *testing.T) {
	t.Parallel()
	repoFixture(t)                                          // holds the database from the first case to the last
	t.Run("ListForTenantPageFiltered", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons, roles := adapters.NewPersonRepository(pool, tx), adapters.NewRoleRepository(pool, tx)
		repo := adapters.NewMembershipRepository(pool, tx)
		tn, other := seedTenant(t, adapters.NewTenantRepository(pool, tx)), seedTenant(t, adapters.NewTenantRepository(pool, tx))
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))

		r, err := role.NewWithPermissions(role.ID(ids.NewV7().String()), tn.ID(), "Filter Role", false, 40, false,
			[]*permission.Permission{permission.FromConstant(permission.IdentityPermissions.Users.View)}, testNow)
		require.NoError(t, err)
		require.NoError(t, roles.Add(ctx, r))

		n := 0
		add := func(active bool, reportsTo memberid.ID, withRole bool) memberid.ID {
			t.Helper()
			n++
			p := seedPerson(t, persons, fmt.Sprintf("flt-%s-%d@example.test", ids.NewV7().String(), n))
			at := testNow.Add(time.Duration(n) * time.Minute)
			m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), at)
			require.NoError(t, err)
			if withRole {
				require.NoError(t, m.AssignRole(r.ID(), at))
			}
			if !reportsTo.IsZero() {
				require.NoError(t, m.AssignManager(reportsTo, at))
			}
			if !active {
				require.NoError(t, m.MarkLeft("left", membership.HandoverPlan{}, at))
			}
			require.NoError(t, repo.Add(ctx, m))
			return m.ID()
		}
		owner := add(true, "", false)
		leaver := add(false, owner, true)
		ex1 := add(true, leaver, false)
		ex2 := add(false, leaver, false)
		ex3 := add(true, owner, true)
		loner := add(true, "", false)

		list := func(f membership.ListFilter) []memberid.ID {
			t.Helper()
			rows, err := repo.ListForTenantPageFiltered(ctx, tn.ID(), f, "", 50)
			require.NoError(t, err)
			out := make([]memberid.ID, 0, len(rows))
			for _, m := range rows {
				out = append(out, m.ID())
			}
			return out
		}
		// newest joined first (joined_at DESC): ids are listed in reverse creation order
		cases := []struct {
			name string
			f    membership.ListFilter
			want []memberid.ID
		}{
			{"direct reports of the leaver, active only", membership.ListFilter{ReportsTo: leaver}, []memberid.ID{ex1}},
			{"direct reports of the leaver, any status", membership.ListFilter{ReportsTo: leaver, Status: membership.FilterAll}, []memberid.ID{ex2, ex1}},
			{"direct reports of the owner, left only", membership.ListFilter{ReportsTo: owner, Status: membership.FilterLeft}, []memberid.ID{leaver}},
			{"no manager", membership.ListFilter{Manager: membership.ManagerNone}, []memberid.ID{loner, owner}},
			{"a manager who left, active members", membership.ListFilter{Manager: membership.ManagerLeft}, []memberid.ID{ex1}},
			{"a manager who left, every status", membership.ListFilter{Manager: membership.ManagerLeft, Status: membership.FilterAll}, []memberid.ID{ex2, ex1}},
			{"role holders, active", membership.ListFilter{RoleID: r.ID()}, []memberid.ID{ex3}},
			{"role holders, every status", membership.ListFilter{RoleID: r.ID(), Status: membership.FilterAll}, []memberid.ID{ex3, leaver}},
			{"role AND manager none", membership.ListFilter{RoleID: r.ID(), Manager: membership.ManagerNone, Status: membership.FilterAll}, nil},
			{"a member of another company matches nobody", membership.ListFilter{ReportsTo: memberid.ID(ids.NewV7().String())}, nil},
		}
		for _, tc := range cases {
			got := list(tc.f)
			if len(tc.want) == 0 {
				require.Empty(t, got, tc.name)
				continue
			}
			require.Equal(t, tc.want, got, tc.name)
		}

		// keyset: one row at a time walks the same set once
		var walked []memberid.ID
		id := ""
		for range 5 {
			rows, err := repo.ListForTenantPageFiltered(ctx, tn.ID(), membership.ListFilter{ReportsTo: owner, Status: membership.FilterAll}, id, 1)
			require.NoError(t, err)
			if len(rows) == 0 {
				break
			}
			walked = append(walked, rows[0].ID())
			id = rows[0].ID().String()
		}
		require.Equal(t, []memberid.ID{ex3, leaver}, walked)

		// the other company's own rows never leak in, whatever the filter
		otherCtx := tenancy.WithID(t.Context(), tenancy.ID(other.ID().String()))
		rows, err := repo.ListForTenantPageFiltered(otherCtx, other.ID(), membership.ListFilter{ReportsTo: owner, Status: membership.FilterAll}, "", 50)
		require.NoError(t, err)
		require.Empty(t, rows)
	})
	t.Run("StatusLeftAndInactiveAreSeparate", func(t *testing.T) { // arch-test:serial shares the parent's database
		w := seedStateWorld(t)
		// newest joined first
		require.Equal(t, []memberid.ID{w.switchedOff}, w.idsByStatus(t, membership.FilterInactive))
		require.Equal(t, []memberid.ID{w.leaver}, w.idsByStatus(t, membership.FilterLeft))
		require.Equal(t, []memberid.ID{w.switchedOff}, w.ids(t, membership.ListFilter{Status: membership.FilterInactive}))
		require.Equal(t, []memberid.ID{w.leaver}, w.ids(t, membership.ListFilter{Status: membership.FilterLeft}))
		require.Equal(t, []memberid.ID{w.underSwitchedOff, w.underLeaver, w.leaver, w.switchedOff, w.active}, w.idsByStatus(t, membership.FilterAll))
		require.ElementsMatch(t, []memberid.ID{w.active, w.underLeaver, w.underSwitchedOff}, w.idsByStatus(t, membership.FilterActive))
	})
	t.Run("CountsLeft", func(t *testing.T) { // arch-test:serial shares the parent's database
		w := seedStateWorld(t)
		got, err := w.repo.CountByStatus(w.ctx, w.tn)
		require.NoError(t, err)
		require.Equal(t, membership.StatusCounts{Active: 3, Inactive: 1, Left: 1}, got)
	})
	t.Run("ManagerLeft", func(t *testing.T) { // arch-test:serial shares the parent's database
		w := seedStateWorld(t)
		require.Equal(t, []memberid.ID{w.underLeaver}, w.ids(t, membership.ListFilter{Manager: membership.ManagerLeft}),
			"a report of a manager who left is listed; a report of a switched-off manager is not")
	})
	// SQL-CONTRACT: q matches name, email, designation or department, any case; a typed % is itself.
	t.Run("DirectorySearch", func(t *testing.T) { // arch-test:serial shares the parent's database
		pool := repoFixture(t)
		tx := pg.NewTransactor(pool)
		persons := adapters.NewPersonRepository(pool, tx)
		repo := adapters.NewMembershipRepository(pool, tx)
		tn := seedTenant(t, adapters.NewTenantRepository(pool, tx))
		ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
		add := func(email, first, designation, department string) memberid.ID {
			t.Helper()
			p := seedPerson(t, persons, email)
			require.NoError(t, persons.UpdateByID(t.Context(), p.ID(), func(x *person.Person) (bool, error) {
				return true, x.UpdateProfile(first, "Member", testNow)
			}))
			m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), testNow)
			require.NoError(t, err)
			require.NoError(t, m.UpdateProfile(designation, department, "", testNow))
			require.NoError(t, repo.Add(ctx, m))
			return m.ID()
		}
		mark := "dq" + ids.NewV7().String()[24:32]
		priya := add(mark+"-one@example.test", "Priya", "", "")
		amit := add(mark+"-two@example.test", "Amit", "Regional Sales Head", "Pharma Distribution")
		for q, want := range map[string][]memberid.ID{
			"PRIYA":         {priya},
			mark + "-two":   {amit},
			"sales head":    {amit},
			"distribution":  {amit},
			mark:            {priya, amit},
			"pri%":          nil,
			"nothing-there": nil,
		} {
			rows, err := repo.ListForTenantPageFiltered(ctx, tn.ID(), membership.ListFilter{Query: q}, "", 50)
			require.NoError(t, err)
			got := make([]memberid.ID, 0, len(rows))
			for _, m := range rows {
				got = append(got, m.ID())
			}
			require.ElementsMatch(t, want, got, q)
		}
	})
}

// states seeds one member per state (plus the reports under a left and a switched-off manager) in a
// fresh tenant and returns the repository, context and ids.
type stateWorld struct {
	repo                          *adapters.MembershipRepository
	ctx                           context.Context
	tn                            tenancy.ID
	active, switchedOff, leaver   memberid.ID
	underLeaver, underSwitchedOff memberid.ID
}

func seedStateWorld(t *testing.T) stateWorld {
	t.Helper()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons := adapters.NewPersonRepository(pool, tx)
	w := stateWorld{repo: adapters.NewMembershipRepository(pool, tx)}
	tn := seedTenant(t, adapters.NewTenantRepository(pool, tx))
	w.tn = tn.ID()
	w.ctx = tenancy.WithID(t.Context(), tenancy.ID(tn.ID().String()))
	n := 0
	add := func(reportsTo memberid.ID, move func(*membership.Membership, time.Time) error) memberid.ID {
		t.Helper()
		n++
		p := seedPerson(t, persons, fmt.Sprintf("st-%s-%d@example.test", ids.NewV7().String(), n))
		at := testNow.Add(time.Duration(n) * time.Minute)
		m, err := membership.New(memberid.ID(ids.NewV7().String()), p.ID(), tn.ID(), memberid.ID(""), at)
		require.NoError(t, err)
		if !reportsTo.IsZero() {
			require.NoError(t, m.AssignManager(reportsTo, at))
		}
		if move != nil {
			require.NoError(t, move(m, at))
		}
		require.NoError(t, w.repo.Add(w.ctx, m))
		return m.ID()
	}
	w.active = add("", nil)
	w.switchedOff = add("", func(m *membership.Membership, at time.Time) error { return m.SwitchOff("away", at) })
	w.leaver = add("", func(m *membership.Membership, at time.Time) error {
		return m.MarkLeft("left", membership.HandoverPlan{}, at)
	})
	w.underLeaver = add(w.leaver, nil)
	w.underSwitchedOff = add(w.switchedOff, nil)
	return w
}

func (w stateWorld) ids(t *testing.T, f membership.ListFilter) []memberid.ID {
	t.Helper()
	rows, err := w.repo.ListForTenantPageFiltered(w.ctx, w.tn, f, "", 50)
	require.NoError(t, err)
	out := make([]memberid.ID, 0, len(rows))
	for _, m := range rows {
		out = append(out, m.ID())
	}
	return out
}

func (w stateWorld) idsByStatus(t *testing.T, s membership.StatusFilter) []memberid.ID {
	t.Helper()
	rows, err := w.repo.ListForTenantPageByStatus(w.ctx, w.tn, s, pagination.FirstPageSortValue(), pagination.FirstPageID, 50)
	require.NoError(t, err)
	out := make([]memberid.ID, 0, len(rows))
	for _, m := range rows {
		out = append(out, m.ID())
	}
	return out
}
