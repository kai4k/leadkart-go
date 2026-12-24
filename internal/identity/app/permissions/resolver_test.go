package permissions_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
)

// testNow is the deterministic instant test fixtures pass to domain
// factories + mutators per the clock-injection refactor.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

func membersWith(t *testing.T, ms ...*membership.Membership) *membershiptest.FakeRepository {
	t.Helper()
	repo := membershiptest.NewFakeRepository()
	for _, m := range ms {
		if err := repo.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func rolesWith(t *testing.T, rs ...*role.Role) *roletest.FakeRepository {
	t.Helper()
	repo := roletest.NewFakeRepository()
	for _, r := range rs {
		if err := repo.Add(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func freshTenantID(t *testing.T) tenancy.ID {
	t.Helper()
	return tenancy.ID(ids.NewV7().String())
}

func newMembership(t *testing.T, tid tenancy.ID) *membership.Membership {
	t.Helper()
	pid := person.ID(ids.NewV7().String())
	mid := memberid.ID(ids.NewV7().String())
	m, err := membership.New(mid, pid, tid, memberid.ID(""), testNow)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	return m
}

func newRoleWith(
	t *testing.T,
	tid tenancy.ID,
	name string,
	perms ...*permission.Permission,
) *role.Role {
	t.Helper()
	r, err := role.New(
		role.ID(ids.NewV7().String()), tid, name,
		false, role.HierarchyLevelDefault, false, testNow)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	for _, p := range perms {
		if err := r.GrantPermission(p, testNow); err != nil {
			t.Fatalf("GrantPermission: %v", err)
		}
	}
	return r
}

func names(perms []*permission.Permission) []string {
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		out = append(out, p.Name())
	}
	slices.Sort(out)
	return out
}

// ----- Resolve --------------------------------------------------------------

func TestResolve_NoRoles_NoOverlay_ReturnsEmpty(t *testing.T) {
	t.Parallel()
	tid := freshTenantID(t)
	m := newMembership(t, tid)
	mems := membersWith(t, m)
	roles := rolesWith(t)
	r := permissions.NewResolver(mems, roles, time.Now)

	got, err := r.Resolve(t.Context(), tid, m.ID())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("Resolve: got %d want 0", len(got))
	}
}

func TestResolve_UnionsRolePermissions(t *testing.T) {
	t.Parallel()
	tid := freshTenantID(t)
	m := newMembership(t, tid)

	view := permission.FromConstant(permission.IdentityPermissions.Roles.View)
	assign := permission.FromConstant(permission.IdentityPermissions.Roles.Assign)
	r1 := newRoleWith(t, tid, "Viewer", view)
	r2 := newRoleWith(t, tid, "Assigner", assign)
	if err := m.AssignRole(r1.ID(), testNow); err != nil {
		t.Fatalf("AssignRole r1: %v", err)
	}
	if err := m.AssignRole(r2.ID(), testNow); err != nil {
		t.Fatalf("AssignRole r2: %v", err)
	}

	mems := membersWith(t, m)
	roles := rolesWith(t, r1, r2)
	res := permissions.NewResolver(mems, roles, time.Now)

	got, err := res.Resolve(t.Context(), tid, m.ID())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := []string{
		permission.IdentityPermissions.Roles.Assign,
		permission.IdentityPermissions.Roles.View,
	}
	if !slices.Equal(names(got), want) {
		t.Fatalf("Resolve names: got %v want %v", names(got), want)
	}
}

func TestResolve_OverlayGrantedExtendsBaseline(t *testing.T) {
	t.Parallel()
	tid := freshTenantID(t)
	m := newMembership(t, tid)
	view := permission.FromConstant(permission.IdentityPermissions.Roles.View)
	r1 := newRoleWith(t, tid, "Viewer", view)
	if err := m.AssignRole(r1.ID(), testNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}
	overlayP := permission.FromConstant(permission.IdentityPermissions.Users.Unlock)
	if err := m.GrantPermission(overlayP, time.Time{}, testNow); err != nil {
		t.Fatalf("GrantPermission overlay: %v", err)
	}

	mems := membersWith(t, m)
	roles := rolesWith(t, r1)
	res := permissions.NewResolver(mems, roles, time.Now)

	got, err := res.Resolve(t.Context(), tid, m.ID())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := []string{
		permission.IdentityPermissions.Roles.View,
		permission.IdentityPermissions.Users.Unlock,
	}
	slices.Sort(want)
	if !slices.Equal(names(got), want) {
		t.Fatalf("Resolve overlay: got %v want %v", names(got), want)
	}
}

func TestResolve_OverlayRevokedSuppressesRoleGrant(t *testing.T) {
	t.Parallel()
	tid := freshTenantID(t)
	m := newMembership(t, tid)
	view := permission.FromConstant(permission.IdentityPermissions.Roles.View)
	assign := permission.FromConstant(permission.IdentityPermissions.Roles.Assign)
	r1 := newRoleWith(t, tid, "Both", view, assign)
	if err := m.AssignRole(r1.ID(), testNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}
	if err := m.RevokePermission(view, testNow); err != nil {
		t.Fatalf("RevokePermission overlay: %v", err)
	}

	mems := membersWith(t, m)
	roles := rolesWith(t, r1)
	res := permissions.NewResolver(mems, roles, time.Now)

	got, err := res.Resolve(t.Context(), tid, m.ID())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !slices.Equal(names(got), []string{permission.IdentityPermissions.Roles.Assign}) {
		t.Fatalf("Resolve revoke: got %v want [Roles.Assign]", names(got))
	}
}

func TestResolve_PropagatesGetByIDError(t *testing.T) {
	t.Parallel()
	res := permissions.NewResolver(membersWith(t), rolesWith(t), time.Now)
	_, err := res.Resolve(t.Context(), freshTenantID(t), memberid.ID(ids.NewV7().String()))
	if !errors.Is(err, membership.ErrNotFound) {
		t.Fatalf("Resolve: got %v want ErrNotFound", err)
	}
}

func TestResolveForLoaded_SkipsMembershipFetch(t *testing.T) {
	t.Parallel()
	tid := freshTenantID(t)
	m := newMembership(t, tid)
	view := permission.FromConstant(permission.IdentityPermissions.Roles.View)
	r1 := newRoleWith(t, tid, "Viewer", view)
	if err := m.AssignRole(r1.ID(), testNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}

	// No GetByID needed — pass mems=nil-equivalent (would panic if used).
	roles := rolesWith(t, r1)
	res := permissions.NewResolver(membersWith(t), roles, time.Now)

	got, err := res.ResolveForLoaded(t.Context(), m)
	if err != nil {
		t.Fatalf("ResolveForLoaded: %v", err)
	}
	if !slices.Equal(names(got), []string{permission.IdentityPermissions.Roles.View}) {
		t.Fatalf("ResolveForLoaded: got %v", names(got))
	}
}

func TestResolveForLoaded_RejectsNil(t *testing.T) {
	t.Parallel()
	res := permissions.NewResolver(membersWith(t), rolesWith(t), time.Now)
	_, err := res.ResolveForLoaded(t.Context(), nil)
	if err == nil {
		t.Fatal("ResolveForLoaded(nil) expected error")
	}
}

// ----- ResolveAuth (Task 22 — JWT claim wiring) -----------------------------

// newSuperAdminRole constructs a role with isSuperAdmin=true.
// Mirror of role.New's constructor — only platform-tenant seed code
// minted these; the test fakes that out to assert the flag flows
// through ResolveAuth.
func newSuperAdminRole(t *testing.T, tid tenancy.ID) *role.Role {
	t.Helper()
	r, err := role.New(
		role.ID(ids.NewV7().String()), tid,
		role.SystemRoles.Platform.SuperAdmin,
		true,                   // IsSystemDefault
		role.HierarchyLevelMin, // top of tree
		true,                   // IsSuperAdmin — the load-bearing flag,
		testNow,
	)
	if err != nil {
		t.Fatalf("role.New super-admin: %v", err)
	}
	return r
}

func TestResolveAuth_NoSuperRole_IsSuperUserFalse(t *testing.T) {
	t.Parallel()
	tid := freshTenantID(t)
	m := newMembership(t, tid)
	view := permission.FromConstant(permission.IdentityPermissions.Roles.View)
	r1 := newRoleWith(t, tid, "Viewer", view)
	if err := m.AssignRole(r1.ID(), testNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}

	mems := membersWith(t, m)
	roles := rolesWith(t, r1)
	res := permissions.NewResolver(mems, roles, time.Now)

	got, err := res.ResolveAuth(t.Context(), m)
	if err != nil {
		t.Fatalf("ResolveAuth: %v", err)
	}
	if got.IsSuperUser {
		t.Fatalf("IsSuperUser: got true, want false (no super-admin role assigned)")
	}
	if !slices.Equal(names(got.Permissions), []string{permission.IdentityPermissions.Roles.View}) {
		t.Fatalf("permissions: got %v want [Roles.View]", names(got.Permissions))
	}
}

func TestResolveAuth_AnySuperRoleAssigned_IsSuperUserTrue(t *testing.T) {
	t.Parallel()
	tid := freshTenantID(t)
	m := newMembership(t, tid)
	regular := newRoleWith(t, tid, "Sales",
		permission.FromConstant(permission.IdentityPermissions.Roles.View))
	super := newSuperAdminRole(t, tid)
	if err := m.AssignRole(regular.ID(), testNow); err != nil {
		t.Fatalf("AssignRole regular: %v", err)
	}
	if err := m.AssignRole(super.ID(), testNow); err != nil {
		t.Fatalf("AssignRole super: %v", err)
	}

	mems := membersWith(t, m)
	roles := rolesWith(t, regular, super)
	res := permissions.NewResolver(mems, roles, time.Now)

	got, err := res.ResolveAuth(t.Context(), m)
	if err != nil {
		t.Fatalf("ResolveAuth: %v", err)
	}
	if !got.IsSuperUser {
		t.Fatalf("IsSuperUser: got false, want true (super-admin role assigned)")
	}
}

func TestResolveAuth_RejectsNil(t *testing.T) {
	t.Parallel()
	res := permissions.NewResolver(membersWith(t), rolesWith(t), time.Now)
	_, err := res.ResolveAuth(t.Context(), nil)
	if err == nil {
		t.Fatal("ResolveAuth(nil) expected error")
	}
}

// ----- Hierarchy resolution (ADR 0054 Option A) ------------------------------

// ADR 0054 Option A: hierarchy is ORGANIZATIONAL only (no permission
// inheritance). Permission resolution remains flat-per-role; the
// parent_role_id chain is consumed by approval workflows (ADR 0055),
// NOT by the resolver. The inheritance-semantic tests were removed
// with the resolver's transitive walk.
func TestResolve_NoParent_FallsBackToFlatBehavior(t *testing.T) {
	// Regression check: roles with no parent_role_id MUST behave
	// identically to the pre-ADR-0054 flat union semantics.
	t.Parallel()
	tid := freshTenantID(t)

	view := permission.FromConstant(permission.IdentityPermissions.Roles.View)
	flat := newRoleWith(t, tid, "Viewer", view) // no parent

	m := newMembership(t, tid)
	if err := m.AssignRole(flat.ID(), testNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}

	mems := membersWith(t, m)
	roles := rolesWith(t, flat)
	res := permissions.NewResolver(mems, roles, time.Now)

	got, err := res.Resolve(t.Context(), tid, m.ID())
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !slices.Equal(names(got), []string{permission.IdentityPermissions.Roles.View}) {
		t.Fatalf("Resolve flat: got %v want [Roles.View]", names(got))
	}
}

func TestResolveAuth_Rank_MostSeniorLiveRole(t *testing.T) {
	t.Parallel()
	tid := freshTenantID(t)
	m := newMembership(t, tid)
	mk := func(name string, level int) *role.Role {
		r, err := role.New(role.ID(ids.NewV7().String()), tid, name, false, level, false, testNow)
		if err != nil {
			t.Fatalf("role.New: %v", err)
		}
		if err := m.AssignRole(r.ID(), testNow); err != nil {
			t.Fatalf("AssignRole: %v", err)
		}
		return r
	}
	r50, r20 := mk("Exec", 50), mk("Mgr", 20)
	mems := membersWith(t, m)
	roles := rolesWith(t, r50, r20)
	got, err := permissions.NewResolver(mems, roles, time.Now).ResolveAuth(t.Context(), m)
	if err != nil {
		t.Fatalf("ResolveAuth: %v", err)
	}
	if got.Rank != authority.RankManager {
		t.Fatalf("Rank = %d, want %d", got.Rank, authority.RankManager)
	}
}

func TestResolveAuth_Rank_NoRolesIsNone(t *testing.T) {
	t.Parallel()
	tid := freshTenantID(t)
	m := newMembership(t, tid)
	mems := membersWith(t, m)
	got, err := permissions.NewResolver(mems, rolesWith(t), time.Now).ResolveAuth(t.Context(), m)
	if err != nil {
		t.Fatalf("ResolveAuth: %v", err)
	}
	if got.Rank != authority.RankNone {
		t.Fatalf("Rank = %d, want RankNone", got.Rank)
	}
}
