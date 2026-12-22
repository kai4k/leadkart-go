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
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestMembershipRepository_ListForTenantPageFiltered(t *testing.T) {
	t.Parallel()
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
	add := func(active bool, reportsTo membership.ID, withRole bool) membership.ID {
		t.Helper()
		n++
		p := seedPerson(t, persons, fmt.Sprintf("flt-%s-%d@example.test", ids.NewV7().String(), n))
		at := testNow.Add(time.Duration(n) * time.Minute)
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn.ID(), membership.ID(""), at)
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

	list := func(f membership.ListFilter) []membership.ID {
		t.Helper()
		rows, err := repo.ListForTenantPageFiltered(ctx, tn.ID(), f, pagination.FirstPageSortValue(), pagination.FirstPageID, 50)
		require.NoError(t, err)
		out := make([]membership.ID, 0, len(rows))
		for _, m := range rows {
			out = append(out, m.ID())
		}
		return out
	}
	// newest joined first (joined_at DESC): ids are listed in reverse creation order
	cases := []struct {
		name string
		f    membership.ListFilter
		want []membership.ID
	}{
		{"direct reports of the leaver, active only", membership.ListFilter{ReportsTo: leaver}, []membership.ID{ex1}},
		{"direct reports of the leaver, any status", membership.ListFilter{ReportsTo: leaver, Status: membership.FilterAll}, []membership.ID{ex2, ex1}},
		{"direct reports of the owner, left only", membership.ListFilter{ReportsTo: owner, Status: membership.FilterLeft}, []membership.ID{leaver}},
		{"no manager", membership.ListFilter{Manager: membership.ManagerNone}, []membership.ID{loner, owner}},
		{"a manager who left, active members", membership.ListFilter{Manager: membership.ManagerLeft}, []membership.ID{ex1}},
		{"a manager who left, every status", membership.ListFilter{Manager: membership.ManagerLeft, Status: membership.FilterAll}, []membership.ID{ex2, ex1}},
		{"role holders, active", membership.ListFilter{RoleID: r.ID()}, []membership.ID{ex3}},
		{"role holders, every status", membership.ListFilter{RoleID: r.ID(), Status: membership.FilterAll}, []membership.ID{ex3, leaver}},
		{"role AND manager none", membership.ListFilter{RoleID: r.ID(), Manager: membership.ManagerNone, Status: membership.FilterAll}, nil},
		{"a member of another company matches nobody", membership.ListFilter{ReportsTo: membership.ID(ids.NewV7().String())}, nil},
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
	var walked []membership.ID
	at, id := pagination.FirstPageSortValue(), pagination.FirstPageID
	for range 5 {
		rows, err := repo.ListForTenantPageFiltered(ctx, tn.ID(), membership.ListFilter{ReportsTo: owner, Status: membership.FilterAll}, at, id, 1)
		require.NoError(t, err)
		if len(rows) == 0 {
			break
		}
		walked = append(walked, rows[0].ID())
		at, id = rows[0].JoinedAt(), rows[0].ID().String()
	}
	require.Equal(t, []membership.ID{ex3, leaver}, walked)

	// the other company's own rows never leak in, whatever the filter
	otherCtx := tenancy.WithID(t.Context(), tenancy.ID(other.ID().String()))
	rows, err := repo.ListForTenantPageFiltered(otherCtx, other.ID(), membership.ListFilter{ReportsTo: owner, Status: membership.FilterAll}, pagination.FirstPageSortValue(), pagination.FirstPageID, 50)
	require.NoError(t, err)
	require.Empty(t, rows)
}

// states seeds one member per state (plus the reports under a left and a switched-off manager) in a
// fresh tenant and returns the repository, context and ids.
type stateWorld struct {
	repo                          *adapters.MembershipRepository
	ctx                           context.Context
	tn                            tenant.ID
	active, switchedOff, leaver   membership.ID
	underLeaver, underSwitchedOff membership.ID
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
	add := func(reportsTo membership.ID, move func(*membership.Membership, time.Time) error) membership.ID {
		t.Helper()
		n++
		p := seedPerson(t, persons, fmt.Sprintf("st-%s-%d@example.test", ids.NewV7().String(), n))
		at := testNow.Add(time.Duration(n) * time.Minute)
		m, err := membership.New(membership.ID(ids.NewV7().String()), p.ID(), tn.ID(), membership.ID(""), at)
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

func (w stateWorld) ids(t *testing.T, f membership.ListFilter) []membership.ID {
	t.Helper()
	rows, err := w.repo.ListForTenantPageFiltered(w.ctx, w.tn, f, pagination.FirstPageSortValue(), pagination.FirstPageID, 50)
	require.NoError(t, err)
	out := make([]membership.ID, 0, len(rows))
	for _, m := range rows {
		out = append(out, m.ID())
	}
	return out
}

func (w stateWorld) idsByStatus(t *testing.T, s membership.StatusFilter) []membership.ID {
	t.Helper()
	rows, err := w.repo.ListForTenantPageByStatus(w.ctx, w.tn, s, pagination.FirstPageSortValue(), pagination.FirstPageID, 50)
	require.NoError(t, err)
	out := make([]membership.ID, 0, len(rows))
	for _, m := range rows {
		out = append(out, m.ID())
	}
	return out
}

func TestMembersFiltered_StatusLeftAndInactiveAreSeparate(t *testing.T) {
	t.Parallel()
	w := seedStateWorld(t)
	// newest joined first
	require.Equal(t, []membership.ID{w.switchedOff}, w.idsByStatus(t, membership.FilterInactive))
	require.Equal(t, []membership.ID{w.leaver}, w.idsByStatus(t, membership.FilterLeft))
	require.Equal(t, []membership.ID{w.switchedOff}, w.ids(t, membership.ListFilter{Status: membership.FilterInactive}))
	require.Equal(t, []membership.ID{w.leaver}, w.ids(t, membership.ListFilter{Status: membership.FilterLeft}))
	require.Equal(t, []membership.ID{w.underSwitchedOff, w.underLeaver, w.leaver, w.switchedOff, w.active}, w.idsByStatus(t, membership.FilterAll))
	require.ElementsMatch(t, []membership.ID{w.active, w.underLeaver, w.underSwitchedOff}, w.idsByStatus(t, membership.FilterActive))
}

func TestCountByStatus_CountsLeft(t *testing.T) {
	t.Parallel()
	w := seedStateWorld(t)
	got, err := w.repo.CountByStatus(w.ctx, w.tn)
	require.NoError(t, err)
	require.Equal(t, membership.StatusCounts{Active: 3, Inactive: 1, Left: 1}, got)
}

func TestMembersFiltered_ManagerLeft(t *testing.T) {
	t.Parallel()
	w := seedStateWorld(t)
	require.Equal(t, []membership.ID{w.underLeaver}, w.ids(t, membership.ListFilter{Manager: membership.ManagerLeft}),
		"a report of a manager who left is listed; a report of a switched-off manager is not")
}
