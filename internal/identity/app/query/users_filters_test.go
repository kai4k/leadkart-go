package query_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// filterOrg is a small company:
//
//	owner (active)
//	├── leaver (left, holds role R)
//	│   ├── ex1 (active)         reports to a manager who left
//	│   └── ex2 (left)
//	└── ex3 (active, holds role R)
//	loner (active, no manager)
type filterOrg struct {
	h                                   query.ListUsersPagedHandler
	owner, leaver, ex1, ex2, ex3, loner membership.ID
	roleR                               role.ID
}

func newFilterOrg(t *testing.T) filterOrg {
	t.Helper()
	persons, mems := persontest.NewFakeRepository(), membershiptest.NewFakeRepository()
	roleR := role.ID("99999999-0000-0000-0000-000000000001")
	n := 0
	add := func(status membership.Status, reportsTo membership.ID, roles ...role.ID) membership.ID {
		t.Helper()
		n++
		pid := person.ID(fmt.Sprintf("11111111-0000-0000-0000-%012d", n))
		if err := persons.Add(t.Context(), newPersonAt(t, pid, fmt.Sprintf("f%d@example.test", n), "F", "Q")); err != nil {
			t.Fatal(err)
		}
		id := membership.ID(fmt.Sprintf("22222222-0000-0000-0000-%012d", n))
		m := membership.UnmarshalFromDB(membership.Snapshot{ID: id, PersonID: pid, TenantID: testTenantID, Status: status,
			JoinedAt: testNow.Add(time.Duration(n) * time.Minute), ReportsTo: reportsTo, RoleAssignments: roles})
		if err := mems.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		return id
	}
	o := filterOrg{roleR: roleR}
	o.owner = add(membership.StatusActive, "")
	o.leaver = add(membership.StatusLeft, o.owner, roleR)
	o.ex1 = add(membership.StatusActive, o.leaver)
	o.ex2 = add(membership.StatusLeft, o.leaver)
	o.ex3 = add(membership.StatusActive, o.owner, roleR)
	o.loner = add(membership.StatusActive, "")
	o.h = query.NewListUsersPagedHandler(mems, persons)
	return o
}

func (o filterOrg) list(t *testing.T, q query.ListUsersPagedQuery) []membership.ID {
	t.Helper()
	q.TenantID, q.PageSize = testTenantID, 50
	page, err := o.h.Handle(t.Context(), q)
	if err != nil {
		t.Fatalf("Handle(%+v): %v", q, err)
	}
	out := make([]membership.ID, 0, len(page.Items))
	for _, v := range page.Items {
		out = append(out, membership.ID(v.MembershipID))
	}
	slices.Sort(out)
	return out
}

func sorted(ids ...membership.ID) []membership.ID { slices.Sort(ids); return ids }

// ADR 0076 5.1: GET /users filters reports_to, manager=none|left, and (the decision's role
// filter) role, on top of the status filter that was there before; they combine with AND.
func TestListUsersPaged_Filters(t *testing.T) {
	t.Parallel()
	o := newFilterOrg(t)
	cases := []struct {
		name string
		q    query.ListUsersPagedQuery
		want []membership.ID
	}{
		{"no filter: the active listing as before", query.ListUsersPagedQuery{}, sorted(o.owner, o.ex1, o.ex3, o.loner)},
		{"status left", query.ListUsersPagedQuery{Status: membership.FilterLeft}, sorted(o.leaver, o.ex2)},
		{"status inactive (switched off) is another listing", query.ListUsersPagedQuery{Status: membership.FilterInactive}, nil},
		{"reports_to, active", query.ListUsersPagedQuery{ReportsTo: o.leaver}, sorted(o.ex1)},
		{"reports_to, any status", query.ListUsersPagedQuery{ReportsTo: o.leaver, Status: membership.FilterAll}, sorted(o.ex1, o.ex2)},
		{"reports_to the owner", query.ListUsersPagedQuery{ReportsTo: o.owner, Status: membership.FilterAll}, sorted(o.leaver, o.ex3)},
		{"manager none", query.ListUsersPagedQuery{Manager: membership.ManagerNone}, sorted(o.owner, o.loner)},
		{"manager left (the leaver's active reports)", query.ListUsersPagedQuery{Manager: membership.ManagerLeft}, sorted(o.ex1)},
		{"manager left, every status", query.ListUsersPagedQuery{Manager: membership.ManagerLeft, Status: membership.FilterAll}, sorted(o.ex1, o.ex2)},
		{"role", query.ListUsersPagedQuery{RoleID: o.roleR}, sorted(o.ex3)},
		{"role, every status", query.ListUsersPagedQuery{RoleID: o.roleR, Status: membership.FilterAll}, sorted(o.leaver, o.ex3)},
		{"role and manager none", query.ListUsersPagedQuery{RoleID: o.roleR, Manager: membership.ManagerNone}, nil},
		{"an unknown manager matches nobody", query.ListUsersPagedQuery{ReportsTo: membership.ID("77777777-0000-0000-0000-000000000001")}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := o.list(t, tc.q)
			if !slices.Equal(got, tc.want) && (len(got) != 0 || len(tc.want) != 0) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// Filtered pages keep the keyset contract: no row repeats or is skipped across pages.
func TestListUsersPaged_FilteredPagesWalkEveryRowOnce(t *testing.T) {
	t.Parallel()
	o := newFilterOrg(t)
	var seen []membership.ID
	q := query.ListUsersPagedQuery{TenantID: testTenantID, Status: membership.FilterAll, ReportsTo: o.owner, PageSize: 1}
	for range 5 {
		page, err := o.h.Handle(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range page.Items {
			seen = append(seen, membership.ID(v.MembershipID))
		}
		if !page.HasMore {
			break
		}
		cur, err := pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListIdentityUsers, testTenantID))
		if err != nil {
			t.Fatal(err)
		}
		q.Cursor = cur
	}
	if !slices.Equal(sorted(seen...), sorted(o.leaver, o.ex3)) || len(seen) != 2 {
		t.Errorf("walked %v, want the owner's two reports once each", seen)
	}
}
