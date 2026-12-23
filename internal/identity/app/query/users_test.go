package query_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/go-cmp/cmp"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"slices"
	"testing"
	"time"
)

// ----- GetUserHandler ------------------------------------------------------

func TestNewGetUserHandler_PanicsOnNilDeps(t *testing.T) {
	t.Parallel()
	mems := membershiptest.NewFakeRepository()
	persons := persontest.NewFakeRepository()
	cases := []struct {
		name string
		fn   func()
	}{
		{"nil memberships", func() {
			_ = query.NewGetUserHandler(nil, persons) // arch-test:ignore-err - test fixture setup
		}},
		{"nil persons", func() {
			_ = query.NewGetUserHandler(mems, nil) // arch-test:ignore-err - test fixture setup
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if r := recover(); r == nil {
					t.Error("expected panic")
				}
			}()
			c.fn()
		})
	}
}

func TestGetUser_RejectsZeroInputs(t *testing.T) {
	t.Parallel()
	h := query.NewGetUserHandler(membershiptest.NewFakeRepository(), persontest.NewFakeRepository())
	cases := []struct {
		name string
		q    query.GetUserQuery
	}{
		{"zero tenant", query.GetUserQuery{MembershipID: testMembershipID}},
		{"zero membership", query.GetUserQuery{TenantID: testTenantID}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := h.Handle(t.Context(), c.q)
			if err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestGetUser_MembershipNotFound(t *testing.T) {
	t.Parallel()
	h := query.NewGetUserHandler(membershiptest.NewFakeRepository(), persontest.NewFakeRepository())
	_, err := h.Handle(t.Context(), query.GetUserQuery{TenantID: testTenantID, MembershipID: testMembershipID})
	if !errors.Is(err, membership.ErrNotFound) {
		t.Fatalf("err = %v, want membership.ErrNotFound", err)
	}
}

func TestGetUser_PersonNotFound(t *testing.T) {
	t.Parallel()
	m := newMembership(t, testMembershipID, testPersonID, testTenantID)
	mems := membershiptest.NewFakeRepository()
	if err := mems.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	persons := persontest.NewFakeRepository()
	h := query.NewGetUserHandler(mems, persons)
	_, err := h.Handle(t.Context(), query.GetUserQuery{TenantID: testTenantID, MembershipID: testMembershipID})
	if !errors.Is(err, person.ErrNotFound) {
		t.Fatalf("err = %v, want person.ErrNotFound", err)
	}
}

func TestGetUser_HappyPath_ComposesAllFields(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	m := newMembership(t, testMembershipID, p.ID(), testTenantID)
	if err := m.UpdateProfile("Sales Lead", "Sales", "OOO", testNow); err != nil {
		t.Fatal(err)
	}
	mgr := memberid.ID("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	if err := m.AssignManager(mgr, testNow); err != nil {
		t.Fatal(err)
	}
	if err := m.AssignRole(testRoleID, testNow); err != nil {
		t.Fatal(err)
	}

	mems := membershiptest.NewFakeRepository()
	if err := mems.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	persons := persontest.NewFakeRepository()
	if err := persons.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}

	h := query.NewGetUserHandler(mems, persons)
	got, err := h.Handle(t.Context(), query.GetUserQuery{TenantID: testTenantID, MembershipID: m.ID()})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	want := query.UserView{
		MembershipID:  m.ID().String(),
		PersonID:      p.ID().String(),
		TenantID:      testTenantID.String(),
		Email:         testEmail,
		FirstName:     "Alice",
		LastName:      "Liddell",
		Status:        membership.StatusActive.String(),
		Designation:   "Sales Lead",
		Department:    "Sales",
		StatusMessage: "OOO",
		JoinedAt:      m.JoinedAt().UTC(),
		LeftAt:        time.Time{},
		ReportsTo:     mgr.String(),
		RoleIDs:       []string{testRoleID.String()},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("UserView (-want +got)\n%s", diff)
	}
}

// ----- ListUsersHandler ----------------------------------------------------

func TestNewListUsersHandler_PanicsOnNilDeps(t *testing.T) {
	t.Parallel()
	mems := membershiptest.NewFakeRepository()
	persons := persontest.NewFakeRepository()
	cases := []struct {
		name string
		fn   func()
	}{
		{"nil memberships", func() {
			_ = query.NewListUsersHandler(nil, persons) // arch-test:ignore-err - test fixture setup
		}},
		{"nil persons", func() {
			_ = query.NewListUsersHandler(mems, nil) // arch-test:ignore-err - test fixture setup
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if r := recover(); r == nil {
					t.Error("expected panic")
				}
			}()
			c.fn()
		})
	}
}

func TestListUsers_RejectsZeroTenant(t *testing.T) {
	t.Parallel()
	h := query.NewListUsersHandler(membershiptest.NewFakeRepository(), persontest.NewFakeRepository())
	_, err := h.Handle(t.Context(), query.ListUsersQuery{})
	if err == nil {
		t.Fatal("expected error on zero tenant")
	}
}

// membershipsErrRepo injects failures on listing methods.
type membershipsErrRepo struct {
	membership.Repository
	listErr     error
	listPageErr error
}

func (r membershipsErrRepo) ListForTenant(ctx context.Context, tID tenancy.ID) ([]*membership.Membership, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.Repository.ListForTenant(ctx, tID)
}

func (r membershipsErrRepo) ListForTenantPage(ctx context.Context, tID tenancy.ID, before time.Time, beforeID string, limit int) ([]*membership.Membership, error) {
	if r.listPageErr != nil {
		return nil, r.listPageErr
	}
	return r.Repository.ListForTenantPage(ctx, tID, before, beforeID, limit)
}

func (r membershipsErrRepo) ListForTenantPageByStatus(ctx context.Context, tID tenancy.ID, f membership.StatusFilter, before time.Time, beforeID string, limit int) ([]*membership.Membership, error) {
	if r.listPageErr != nil {
		return nil, r.listPageErr
	}
	return r.Repository.ListForTenantPageByStatus(ctx, tID, f, before, beforeID, limit)
}

func TestListUsers_PropagatesListError(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("list boom")
	mems := membershipsErrRepo{Repository: membershiptest.NewFakeRepository(), listErr: sentinel}
	h := query.NewListUsersHandler(mems, persontest.NewFakeRepository())
	_, err := h.Handle(t.Context(), query.ListUsersQuery{TenantID: testTenantID})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
}

// personsErrRepo injects failure on the batch-hydration path.
type personsErrRepo struct {
	person.Repository
	getByIDsErr error
}

func (r personsErrRepo) GetByIDs(ctx context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {
	if r.getByIDsErr != nil {
		return nil, r.getByIDsErr
	}
	return r.Repository.GetByIDs(ctx, ids)
}

func TestListUsers_PropagatesHydrateError(t *testing.T) {
	t.Parallel()
	mems := membershiptest.NewFakeRepository()
	sentinel := errors.New("hydrate boom")
	persons := personsErrRepo{Repository: persontest.NewFakeRepository(), getByIDsErr: sentinel}
	h := query.NewListUsersHandler(mems, persons)
	_, err := h.Handle(t.Context(), query.ListUsersQuery{TenantID: testTenantID})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
}

func TestListUsers_PersonAbsentDuringHydrate_Returns404(t *testing.T) {
	t.Parallel()
	// Membership references a Person not in the repo (race-with-soft-delete simulation).
	m := newMembership(t, testMembershipID, testPersonID, testTenantID)
	mems := membershiptest.NewFakeRepository()
	if err := mems.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	persons := persontest.NewFakeRepository() // empty — Person absent
	h := query.NewListUsersHandler(mems, persons)
	_, err := h.Handle(t.Context(), query.ListUsersQuery{TenantID: testTenantID})
	if !errors.Is(err, person.ErrNotFound) {
		t.Fatalf("err = %v, want person.ErrNotFound", err)
	}
}

func TestListUsers_HappyPath_HydratesAllRows(t *testing.T) {
	t.Parallel()
	// Seed two memberships + two persons; verify both are hydrated.
	p1 := newPersonAt(t, person.ID("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"), faketest.New(t).Email("p1"), "Person", "One")
	p2 := newPersonAt(t, person.ID("bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"), faketest.New(t).Email("p2"), "Person", "Two")
	m1 := newMembership(t, memberid.ID("cccccccc-cccc-cccc-cccc-cccccccccccc"), p1.ID(), testTenantID)
	m2 := newMembership(t, memberid.ID("dddddddd-dddd-dddd-dddd-dddddddddddd"), p2.ID(), testTenantID)

	mems := membershiptest.NewFakeRepository()
	if err := mems.Add(t.Context(), m1); err != nil {
		t.Fatal(err)
	}
	if err := mems.Add(t.Context(), m2); err != nil {
		t.Fatal(err)
	}
	persons := persontest.NewFakeRepository()
	if err := persons.Add(t.Context(), p1); err != nil {
		t.Fatal(err)
	}
	if err := persons.Add(t.Context(), p2); err != nil {
		t.Fatal(err)
	}

	h := query.NewListUsersHandler(mems, persons)
	got, err := h.Handle(t.Context(), query.ListUsersQuery{TenantID: testTenantID})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	for _, v := range got {
		if v.MembershipID == "" || v.PersonID == "" || v.Email == "" {
			t.Errorf("missing field: %+v", v)
		}
	}
}

// ----- ListUsersPagedHandler -----------------------------------------------

func TestNewListUsersPagedHandler_PanicsOnNilDeps(t *testing.T) {
	t.Parallel()
	mems := membershiptest.NewFakeRepository()
	persons := persontest.NewFakeRepository()
	cases := []struct {
		name string
		fn   func()
	}{
		{"nil memberships", func() {
			_ = query.NewListUsersPagedHandler(nil, persons) // arch-test:ignore-err - test fixture setup
		}},
		{"nil persons", func() {
			_ = query.NewListUsersPagedHandler(mems, nil) // arch-test:ignore-err - test fixture setup
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if r := recover(); r == nil {
					t.Error("expected panic")
				}
			}()
			c.fn()
		})
	}
}

func TestListUsersPaged_RejectsZeroTenant(t *testing.T) {
	t.Parallel()
	h := query.NewListUsersPagedHandler(membershiptest.NewFakeRepository(), persontest.NewFakeRepository())
	_, err := h.Handle(t.Context(), query.ListUsersPagedQuery{})
	if err == nil {
		t.Fatal("expected error on zero tenant")
	}
}

func TestListUsersPaged_PropagatesListError(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("page boom")
	mems := membershipsErrRepo{Repository: membershiptest.NewFakeRepository(), listPageErr: sentinel}
	h := query.NewListUsersPagedHandler(mems, persontest.NewFakeRepository())
	_, err := h.Handle(t.Context(), query.ListUsersPagedQuery{TenantID: testTenantID})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
}

func TestListUsersPaged_PropagatesHydrateError(t *testing.T) {
	t.Parallel()
	mems := membershiptest.NewFakeRepository()
	// Seed one row so the page query returns IDs the hydrate path consumes.
	p := newPerson(t)
	m := newMembership(t, testMembershipID, p.ID(), testTenantID)
	if err := mems.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("hydrate boom")
	persons := personsErrRepo{Repository: persontest.NewFakeRepository(), getByIDsErr: sentinel}
	h := query.NewListUsersPagedHandler(mems, persons)
	_, err := h.Handle(t.Context(), query.ListUsersPagedQuery{TenantID: testTenantID, PageSize: 10})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
}

func TestListUsersPaged_PersonAbsent_Returns404(t *testing.T) {
	t.Parallel()
	m := newMembership(t, testMembershipID, testPersonID, testTenantID)
	mems := membershiptest.NewFakeRepository()
	if err := mems.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	h := query.NewListUsersPagedHandler(mems, persontest.NewFakeRepository())
	_, err := h.Handle(t.Context(), query.ListUsersPagedQuery{TenantID: testTenantID, PageSize: 10})
	if !errors.Is(err, person.ErrNotFound) {
		t.Fatalf("err = %v, want person.ErrNotFound", err)
	}
}

func TestListUsersPaged_HappyPath_FirstPageSentinelAdmitsAllRows(t *testing.T) {
	t.Parallel()
	persons := persontest.NewFakeRepository()
	mems := membershiptest.NewFakeRepository()
	for i := range 3 {
		pid := person.ID(fmt.Sprintf("11111111-0000-0000-0000-00000000000%d", i))
		p := newPersonAt(t, pid, fmt.Sprintf("p%d@example.test", i), "P", "Q")
		if err := persons.Add(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		// Stagger joinedAt so paging is deterministic.
		mid := memberid.ID(fmt.Sprintf("22222222-0000-0000-0000-00000000000%d", i))
		m, err := membership.New(mid, p.ID(), testTenantID, memberid.ID(""), testNow.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if err := mems.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	h := query.NewListUsersPagedHandler(mems, persons)
	page, err := h.Handle(t.Context(), query.ListUsersPagedQuery{
		TenantID: testTenantID,
		PageSize: 10, // larger than result set — no next cursor
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 3 {
		t.Errorf("items = %d, want 3", len(page.Items))
	}
	if page.HasMore {
		t.Errorf("HasMore = true, want false")
	}
	if page.NextCursor != "" {
		t.Errorf("NextCursor = %q, want empty", page.NextCursor)
	}
}

func TestListUsersPaged_PageBoundary_EmitsNextCursor(t *testing.T) {
	t.Parallel()
	persons := persontest.NewFakeRepository()
	mems := membershiptest.NewFakeRepository()
	for i := range 3 {
		pid := person.ID(fmt.Sprintf("11111111-0000-0000-0000-00000000000%d", i))
		p := newPersonAt(t, pid, fmt.Sprintf("p%d@example.test", i), "P", "Q")
		if err := persons.Add(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		mid := memberid.ID(fmt.Sprintf("22222222-0000-0000-0000-00000000000%d", i))
		m, err := membership.New(mid, p.ID(), testTenantID, memberid.ID(""), testNow.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if err := mems.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	h := query.NewListUsersPagedHandler(mems, persons)
	page, err := h.Handle(t.Context(), query.ListUsersPagedQuery{
		TenantID: testTenantID,
		PageSize: 2, // less than 3 results → HasMore=true
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 2 {
		t.Errorf("items = %d, want 2", len(page.Items))
	}
	if !page.HasMore {
		t.Errorf("HasMore = false, want true")
	}
	if page.NextCursor == "" {
		t.Errorf("NextCursor empty; want non-empty")
	}
}

func TestListUsersPaged_ClampZeroPageSize(t *testing.T) {
	t.Parallel()
	// PageSize=0 is clamped to DefaultPageSize internally.
	mems := membershiptest.NewFakeRepository()
	h := query.NewListUsersPagedHandler(mems, persontest.NewFakeRepository())
	page, err := h.Handle(t.Context(), query.ListUsersPagedQuery{TenantID: testTenantID, PageSize: 0})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if page.HasMore {
		t.Errorf("empty repo HasMore=true")
	}
}

func TestListUsersPaged_HonoursCursor(t *testing.T) {
	t.Parallel()
	persons := persontest.NewFakeRepository()
	mems := membershiptest.NewFakeRepository()
	// Stagger joinedAts so cursor predicate cuts cleanly.
	for i := range 3 {
		pid := person.ID(fmt.Sprintf("11111111-0000-0000-0000-00000000000%d", i))
		p := newPersonAt(t, pid, fmt.Sprintf("p%d@example.test", i), "P", "Q")
		if err := persons.Add(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		mid := memberid.ID(fmt.Sprintf("22222222-0000-0000-0000-00000000000%d", i))
		m, err := membership.New(mid, p.ID(), testTenantID, memberid.ID(""), testNow.Add(time.Duration(i)*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := mems.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	// Cursor at the second joinedAt — should return the row joined before it.
	cursor := pagination.Cursor{
		SortValue: testNow.Add(1 * time.Hour),
		ID:        "33333333-0000-0000-0000-00000000000z", // > any seeded ID lexicographically
	}
	h := query.NewListUsersPagedHandler(mems, persons)
	page, err := h.Handle(t.Context(), query.ListUsersPagedQuery{
		TenantID: testTenantID,
		Cursor:   cursor,
		PageSize: 10,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	// joinedAt[0] strictly before cursor → admitted.
	// joinedAt[1] equal but cursor ID lexicographically greater → also admitted.
	if got, want := len(page.Items), 2; got != want {
		t.Errorf("items = %d, want %d", got, want)
	}
}

var _ = role.HierarchyLevelDefault // keep roletest import alive

// ----- ?status= listing + counts --------------------------------------------

// statusWorld seeds two active members and one deactivated one in the test tenant,
// plus one active member of another tenant that no listing may show.
func statusWorld(t *testing.T) (*membershiptest.FakeRepository, *persontest.FakeRepository, map[string]memberid.ID) {
	t.Helper()
	persons := persontest.NewFakeRepository()
	mems := membershiptest.NewFakeRepository()
	ids := map[string]memberid.ID{}
	add := func(key string, i int, tenantID tenancy.ID, deactivate bool) {
		pid := person.ID(fmt.Sprintf("33333333-0000-0000-0000-00000000000%d", i))
		if err := persons.Add(t.Context(), newPersonAt(t, pid, fmt.Sprintf("s%d@example.test", i), "S", "T")); err != nil {
			t.Fatal(err)
		}
		mid := memberid.ID(fmt.Sprintf("44444444-0000-0000-0000-00000000000%d", i))
		m, err := membership.New(mid, pid, tenantID, memberid.ID(""), testNow.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if deactivate {
			if err := m.SwitchOff("switched off", testNow.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		if err := mems.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		ids[key] = mid
	}
	add("a1", 1, testTenantID, false)
	add("a2", 2, testTenantID, false)
	add("gone", 3, testTenantID, true)
	add("foreign", 4, tenancy.ID("99999999-9999-9999-9999-999999999999"), false)
	return mems, persons, ids
}

func TestListUsersPaged_StatusFilter(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status membership.StatusFilter
		want   []string
	}{
		{"default is active", "", []string{"a2", "a1"}},
		{"active", membership.FilterActive, []string{"a2", "a1"}},
		{"inactive", membership.FilterInactive, []string{"gone"}},
		{"all", membership.FilterAll, []string{"gone", "a2", "a1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			mems, persons, ids := statusWorld(t)
			page, err := query.NewListUsersPagedHandler(mems, persons).Handle(t.Context(),
				query.ListUsersPagedQuery{TenantID: testTenantID, PageSize: 10, Status: c.status})
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, v := range page.Items {
				for k, id := range ids {
					if id.String() == v.MembershipID {
						got = append(got, k)
					}
				}
			}
			if diff := cmp.Diff(c.want, got); diff != "" {
				t.Errorf("listed (-want +got): %s", diff)
			}
		})
	}
}

func TestListUsersPaged_InactivePagesByCursor(t *testing.T) {
	t.Parallel()
	mems, persons, _ := statusWorld(t)
	h := query.NewListUsersPagedHandler(mems, persons)
	p1, err := h.Handle(t.Context(), query.ListUsersPagedQuery{TenantID: testTenantID, PageSize: 1, Status: membership.FilterAll})
	if err != nil || len(p1.Items) != 1 || !p1.HasMore {
		t.Fatalf("page 1 = %+v, %v; want one item and more", p1, err)
	}
	cur, err := pagination.Decode(p1.NextCursor, pagination.BindTenant(pagination.ListIdentityUsers, testTenantID))
	if err != nil {
		t.Fatal(err)
	}
	p2, err := h.Handle(t.Context(), query.ListUsersPagedQuery{TenantID: testTenantID, PageSize: 5, Status: membership.FilterAll, Cursor: cur})
	if err != nil || len(p2.Items) != 2 {
		t.Fatalf("page 2 = %+v, %v; want the other two", p2, err)
	}
}

func TestCountUsersByStatus(t *testing.T) {
	t.Parallel()
	mems, _, _ := statusWorld(t)
	got, err := query.NewCountUsersByStatusHandler(mems).Handle(t.Context(), query.CountUsersByStatusQuery{TenantID: testTenantID})
	if err != nil {
		t.Fatal(err)
	}
	if want := (query.UserStatusCounts{Active: 2, Inactive: 1}); got != want {
		t.Errorf("counts = %+v, want %+v (another tenant's member must not count)", got, want)
	}
	if _, err := query.NewCountUsersByStatusHandler(mems).Handle(t.Context(), query.CountUsersByStatusQuery{}); err == nil {
		t.Error("a zero tenant was accepted")
	}
}

const callerMembershipID = memberid.ID("99999999-9999-9999-9999-999999999999")

// overridesWorld is one tenant with a member (level-50 role) holding a permanent
// grant, a time-bound grant, an expired grant and a revocation.
func overridesWorld(t *testing.T) (query.GetUserOverridesHandler, time.Time) {
	t.Helper()
	return overridesWorldAt(t, func() time.Time { return testNow })
}

// overridesWorldAt is [overridesWorld] read at the given clock.
func overridesWorldAt(t *testing.T, now func() time.Time) (query.GetUserOverridesHandler, time.Time) {
	t.Helper()
	p := newPerson(t)
	m := newMembership(t, testMembershipID, p.ID(), testTenantID)
	r := newRole(t, testRoleID, testTenantID, "Executive")
	if err := m.AssignRole(r.ID(), testNow); err != nil {
		t.Fatal(err)
	}
	id := permission.IdentityPermissions
	expiry := testNow.Add(72 * time.Hour)
	if err := m.ReplacePermissionOverrides([]membership.GrantedOverride{
		{Permission: permission.FromConstant(id.Tasks.WorkItems.Read)},
		{Permission: permission.FromConstant(id.Tasks.WorkItems.Manage), ExpiresAt: expiry},
		{Permission: permission.FromConstant(id.Users.View), ExpiresAt: testNow.Add(-time.Hour)},
	}, []*permission.Permission{permission.FromConstant(id.Roles.View)}, testNow); err != nil {
		t.Fatal(err)
	}
	mems := membershiptest.NewFakeRepository()
	if err := mems.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	roles := roletest.NewFakeRepository()
	if err := roles.Add(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	persons := persontest.NewFakeRepository()
	if err := persons.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return query.NewGetUserOverridesHandler(mems, roles, persons, now), expiry
}

func actorOfRank(t *testing.T, id memberid.ID, rank int, super bool) authority.Actor {
	t.Helper()
	a, err := authority.NewActor(authority.ActorInput{MembershipID: id, TenantID: testTenantID, Rank: &rank, IsSuperUser: super})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestGetUserOverrides_SeniorCallerSeesLiveOverridesWithExpiry(t *testing.T) {
	t.Parallel()
	h, expiry := overridesWorld(t)
	id := permission.IdentityPermissions
	got, err := h.Handle(t.Context(), query.GetUserOverridesQuery{
		TenantID: testTenantID, MembershipID: testMembershipID, Actor: actorOfRank(t, callerMembershipID, 10, false)})
	if err != nil || !got.Visible {
		t.Fatalf("Handle = %v, visible=%v, want the overrides", err, got.Visible)
	}
	want := query.UserOverridesView{
		Visible: true,
		Granted: []query.OverrideView{
			{Name: id.Tasks.WorkItems.Manage, ExpiresAt: expiry},
			{Name: id.Tasks.WorkItems.Read},
		},
		Revoked: []string{id.Roles.View},
		// the version of exactly the live set shown: what a save must send back
		Version: authority.Overrides{
			Granted: []authority.Override{{Name: id.Tasks.WorkItems.Read}, {Name: id.Tasks.WorkItems.Manage, ExpiresAt: expiry}},
			Revoked: []string{id.Roles.View},
		}.Version(),
	}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("overrides (-want +got): %s (an expired grant must not be listed; a permanent grant has a zero expiry)", d)
	}
}

func TestGetUserOverrides_CallersWhoMayNotChangeThemSeeNothing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		actor func(t *testing.T) authority.Actor
	}{
		{"the zero actor", func(*testing.T) authority.Actor { return authority.Actor{} }},
		{"a peer of the same rank", func(t *testing.T) authority.Actor { return actorOfRank(t, callerMembershipID, 50, false) }},
		{"a junior", func(t *testing.T) authority.Actor { return actorOfRank(t, callerMembershipID, 60, false) }},
		{"the member themself", func(t *testing.T) authority.Actor { return actorOfRank(t, testMembershipID, 10, false) }},
		{"a caller with no rank claim", func(t *testing.T) authority.Actor {
			a, err := authority.NewActor(authority.ActorInput{MembershipID: callerMembershipID, TenantID: testTenantID})
			if err != nil {
				t.Fatal(err)
			}
			return a
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h, _ := overridesWorld(t)
			got, err := h.Handle(t.Context(), query.GetUserOverridesQuery{
				TenantID: testTenantID, MembershipID: testMembershipID, Actor: c.actor(t)})
			if err != nil {
				t.Fatalf("Handle: %v, want no error (absent, not refused)", err)
			}
			if got.Visible || len(got.Granted) != 0 || len(got.Revoked) != 0 || got.Version != "" {
				t.Errorf("a caller who may not change the overrides got %+v", got)
			}
		})
	}
}

// The version is of the LIVE set, so it changes the moment a time-bound grant
// expires: a form opened before the expiry cannot be saved after it.
func TestGetUserOverrides_TheVersionChangesWhenAGrantExpires(t *testing.T) {
	t.Parallel()
	read := func(at time.Time) query.UserOverridesView {
		h, _ := overridesWorldAt(t, func() time.Time { return at })
		got, err := h.Handle(t.Context(), query.GetUserOverridesQuery{
			TenantID: testTenantID, MembershipID: testMembershipID, Actor: actorOfRank(t, callerMembershipID, 10, false)})
		if err != nil || !got.Visible {
			t.Fatalf("Handle at %v = %v, visible=%v", at, err, got.Visible)
		}
		return got
	}
	before, stillBefore := read(testNow), read(testNow.Add(71*time.Hour))
	after := read(testNow.Add(72 * time.Hour)) // the instant of expiry is expired
	if before.Version == "" || before.Version != stillBefore.Version {
		t.Errorf("versions %q and %q while nothing changed, want the same non-empty version", before.Version, stillBefore.Version)
	}
	if after.Version == before.Version {
		t.Errorf("the version is still %q after the time-bound grant expired (granted now %+v)", after.Version, after.Granted)
	}
	if len(after.Granted) != 1 {
		t.Errorf("granted after the expiry = %+v, want only the permanent grant", after.Granted)
	}
}

func TestGetUserOverrides_AnotherTenantIsNotFound(t *testing.T) {
	t.Parallel()
	h, _ := overridesWorld(t)
	_, err := h.Handle(t.Context(), query.GetUserOverridesQuery{
		TenantID: "aaaaaaaa-0000-0000-0000-000000000001", MembershipID: testMembershipID, Actor: actorOfRank(t, callerMembershipID, 10, false)})
	if err == nil {
		t.Fatal("a membership of another tenant was read")
	}
}

func TestGetUserOverrides_RejectsZeroInputsAndNilDeps(t *testing.T) {
	t.Parallel()
	h, _ := overridesWorld(t)
	if _, err := h.Handle(t.Context(), query.GetUserOverridesQuery{MembershipID: testMembershipID}); err == nil {
		t.Error("zero tenant accepted")
	}
	if _, err := h.Handle(t.Context(), query.GetUserOverridesQuery{TenantID: testTenantID}); err == nil {
		t.Error("zero membership accepted")
	}
	defer func() {
		if recover() == nil {
			t.Error("nil repositories did not panic")
		}
	}()
	_ = query.NewGetUserOverridesHandler(nil, roletest.NewFakeRepository(), persontest.NewFakeRepository(), nil) // arch-test:ignore-err - panic check
}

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
	owner, leaver, ex1, ex2, ex3, loner memberid.ID
	roleR                               role.ID
}

func newFilterOrg(t *testing.T) filterOrg {
	t.Helper()
	persons, mems := persontest.NewFakeRepository(), membershiptest.NewFakeRepository()
	roleR := role.ID("99999999-0000-0000-0000-000000000001")
	n := 0
	add := func(status membership.Status, reportsTo memberid.ID, roles ...role.ID) memberid.ID {
		t.Helper()
		n++
		pid := person.ID(fmt.Sprintf("11111111-0000-0000-0000-%012d", n))
		if err := persons.Add(t.Context(), newPersonAt(t, pid, fmt.Sprintf("f%d@example.test", n), "F", "Q")); err != nil {
			t.Fatal(err)
		}
		id := memberid.ID(fmt.Sprintf("22222222-0000-0000-0000-%012d", n))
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

func (o filterOrg) list(t *testing.T, q query.ListUsersPagedQuery) []memberid.ID {
	t.Helper()
	q.TenantID, q.PageSize = testTenantID, 50
	page, err := o.h.Handle(t.Context(), q)
	if err != nil {
		t.Fatalf("Handle(%+v): %v", q, err)
	}
	out := make([]memberid.ID, 0, len(page.Items))
	for _, v := range page.Items {
		out = append(out, memberid.ID(v.MembershipID))
	}
	slices.Sort(out)
	return out
}

func sorted(ids ...memberid.ID) []memberid.ID { slices.Sort(ids); return ids }

// ADR 0076 5.1: GET /users filters reports_to, manager=none|left, and (the decision's role
// filter) role, on top of the status filter that was there before; they combine with AND.
func TestListUsersPaged_Filters(t *testing.T) {
	t.Parallel()
	o := newFilterOrg(t)
	cases := []struct {
		name string
		q    query.ListUsersPagedQuery
		want []memberid.ID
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
		{"an unknown manager matches nobody", query.ListUsersPagedQuery{ReportsTo: memberid.ID("77777777-0000-0000-0000-000000000001")}, nil},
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
	var seen []memberid.ID
	q := query.ListUsersPagedQuery{TenantID: testTenantID, Status: membership.FilterAll, ReportsTo: o.owner, PageSize: 1}
	for range 5 {
		page, err := o.h.Handle(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range page.Items {
			seen = append(seen, memberid.ID(v.MembershipID))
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
