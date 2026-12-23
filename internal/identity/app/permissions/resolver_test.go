package permissions_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// testNow is the deterministic instant test fixtures pass to domain
// factories + mutators per the clock-injection refactor.
var testNow = time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

// fakeMembershipRepo / fakeRoleRepo are minimal in-memory impls of the
// domain Repository contracts. They cover the specific call shapes the
// Resolver uses; full repo behaviour (UnitOfWork tx-joining via
// pg.TxFromContext + outbox event drain — see ADR 0047) lives in the
// adapter integration tests.
type fakeMembershipRepo struct {
	memberships map[memberid.ID]*membership.Membership
	getErr      error
}

func (f *fakeMembershipRepo) GetByID(_ context.Context, tenantID tenancy.ID, id memberid.ID) (*membership.Membership, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	m, ok := f.memberships[id]
	if !ok {
		return nil, membership.ErrNotFound
	}
	if m.TenantID() != tenantID {
		return nil, membership.ErrNotFound
	}
	return m, nil
}

func (f *fakeMembershipRepo) Add(context.Context, *membership.Membership) error {
	return errors.New("fake: Add unused")
}
func (f *fakeMembershipRepo) AddMany(context.Context, tenancy.ID, []*membership.Membership) error {
	return errors.New("fake: AddMany unused")
}
func (f *fakeMembershipRepo) ListByEmails(context.Context, tenancy.ID, []email.Address) ([]membership.MemberByEmail, error) {
	return nil, errors.New("fake: ListByEmails unused")
}
func (f *fakeMembershipRepo) ListCurrentRefsForPersons(context.Context, []person.ID) (map[person.ID][]membership.Ref, error) {
	return nil, errors.New("fake: ListCurrentRefsForPersons unused")
}
func (f *fakeMembershipRepo) UpdateByID(context.Context, tenancy.ID, memberid.ID, func(*membership.Membership) (bool, error)) error {
	return errors.New("fake: UpdateByID unused")
}
func (f *fakeMembershipRepo) GetActiveForPersonInTenant(context.Context, tenancy.ID, person.ID) (*membership.Membership, error) {
	return nil, errors.New("fake: GetActiveForPersonInTenant unused")
}
func (f *fakeMembershipRepo) ListActiveForPerson(context.Context, person.ID) ([]*membership.Membership, error) {
	return nil, errors.New("fake: ListActiveForPerson unused")
}
func (f *fakeMembershipRepo) ListForTenant(context.Context, tenancy.ID) ([]*membership.Membership, error) {
	return nil, errors.New("fake: ListForTenant unused")
}
func (f *fakeMembershipRepo) GetByIDs(context.Context, tenancy.ID, []memberid.ID) ([]*membership.Membership, error) {
	return nil, errors.New("fake: GetByIDs unused")
}
func (f *fakeMembershipRepo) ListHoldingRole(context.Context, tenancy.ID, role.ID) ([]*membership.Membership, error) {
	return nil, errors.New("fake: ListHoldingRole unused")
}

func (f *fakeMembershipRepo) ListReportingLinks(context.Context, tenancy.ID, []memberid.ID) ([]*membership.Membership, error) {
	return nil, errors.New("fake: ListReportingLinks unused")
}

func (f *fakeMembershipRepo) ListDirectReports(context.Context, tenancy.ID, memberid.ID) ([]*membership.Membership, error) {
	return nil, errors.New("fake: ListDirectReports unused")
}

func (f *fakeMembershipRepo) GetSubtreeHeight(context.Context, tenancy.ID, memberid.ID) (int, error) {
	return 0, errors.New("fake: GetSubtreeHeight unused")
}

func (f *fakeMembershipRepo) GetDepths(context.Context, tenancy.ID, []memberid.ID) (map[memberid.ID]int, error) {
	return nil, errors.New("fake: GetDepths unused")
}

func (f *fakeMembershipRepo) ListCurrentByMobiles(context.Context, tenancy.ID, []string) (map[string]membership.MobileHolder, error) {
	return nil, errors.New("fake: ListCurrentByMobiles unused")
}

func (f *fakeMembershipRepo) ListAllForPerson(context.Context, person.ID) ([]*membership.Membership, error) {
	return nil, errors.New("fake: ListAllForPerson unused")
}
func (f *fakeMembershipRepo) ListCurrentRefsForPersonInTx(context.Context, person.ID) ([]membership.Ref, error) {
	return nil, errors.New("fake: ListCurrentRefsForPersonInTx unused")
}
func (f *fakeMembershipRepo) ListForTenantPage(context.Context, tenancy.ID, time.Time, string, int) ([]*membership.Membership, error) {
	return nil, errors.New("fake: ListForTenantPage unused")
}
func (f *fakeMembershipRepo) ListForTenantPageByStatus(context.Context, tenancy.ID, membership.StatusFilter, time.Time, string, int) ([]*membership.Membership, error) {
	return nil, errors.New("fake: ListForTenantPageByStatus unused")
}
func (f *fakeMembershipRepo) ListForTenantPageFiltered(context.Context, tenancy.ID, membership.ListFilter, time.Time, string, int) ([]*membership.Membership, error) {
	return nil, errors.New("fake: ListForTenantPageFiltered unused")
}
func (f *fakeMembershipRepo) CountByStatus(context.Context, tenancy.ID) (membership.StatusCounts, error) {
	return membership.StatusCounts{}, errors.New("fake: CountByStatus unused")
}
func (f *fakeMembershipRepo) ExistsActiveSuperAdmin(context.Context, tenancy.ID) (bool, error) {
	return false, nil
}

type fakeRoleRepo struct {
	roles map[role.ID]*role.Role
}

func (f *fakeRoleRepo) GetByIDs(_ context.Context, tenantID tenancy.ID, ids []role.ID) ([]*role.Role, error) {
	out := make([]*role.Role, 0, len(ids))
	for _, id := range ids {
		if r, ok := f.roles[id]; ok && r.IsActive() && r.TenantID() == tenantID {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeRoleRepo) GetByIDsIncludingInactive(context.Context, tenancy.ID, []role.ID) ([]*role.Role, error) {
	return nil, errors.New("fake: GetByIDsIncludingInactive unused")
}

func (f *fakeRoleRepo) Add(context.Context, *role.Role) error {
	return errors.New("fake: Add unused")
}
func (f *fakeRoleRepo) UpdateByID(context.Context, tenancy.ID, role.ID, func(*role.Role) (bool, error)) error {
	return errors.New("fake: UpdateByID unused")
}
func (f *fakeRoleRepo) GetByID(context.Context, tenancy.ID, role.ID) (*role.Role, error) {
	return nil, errors.New("fake: GetByID unused")
}
func (f *fakeRoleRepo) GetByTenantAndName(context.Context, tenancy.ID, string) (*role.Role, error) {
	return nil, errors.New("fake: GetByTenantAndName unused")
}
func (f *fakeRoleRepo) ListByTenant(context.Context, tenancy.ID) ([]*role.Role, error) {
	return nil, errors.New("fake: ListByTenant unused")
}

// ----- helpers --------------------------------------------------------------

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
	mems := &fakeMembershipRepo{memberships: map[memberid.ID]*membership.Membership{m.ID(): m}}
	roles := &fakeRoleRepo{roles: map[role.ID]*role.Role{}}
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

	mems := &fakeMembershipRepo{memberships: map[memberid.ID]*membership.Membership{m.ID(): m}}
	roles := &fakeRoleRepo{roles: map[role.ID]*role.Role{r1.ID(): r1, r2.ID(): r2}}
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

	mems := &fakeMembershipRepo{memberships: map[memberid.ID]*membership.Membership{m.ID(): m}}
	roles := &fakeRoleRepo{roles: map[role.ID]*role.Role{r1.ID(): r1}}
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

	mems := &fakeMembershipRepo{memberships: map[memberid.ID]*membership.Membership{m.ID(): m}}
	roles := &fakeRoleRepo{roles: map[role.ID]*role.Role{r1.ID(): r1}}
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
	sentinel := errors.New("repo down")
	mems := &fakeMembershipRepo{
		memberships: map[memberid.ID]*membership.Membership{},
		getErr:      sentinel,
	}
	res := permissions.NewResolver(mems, &fakeRoleRepo{}, time.Now)
	_, err := res.Resolve(t.Context(), freshTenantID(t), memberid.ID(ids.NewV7().String()))
	if !errors.Is(err, sentinel) {
		t.Fatalf("Resolve: got %v want sentinel", err)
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
	roles := &fakeRoleRepo{roles: map[role.ID]*role.Role{r1.ID(): r1}}
	res := permissions.NewResolver(&fakeMembershipRepo{
		memberships: map[memberid.ID]*membership.Membership{},
	}, roles, time.Now)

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
	res := permissions.NewResolver(&fakeMembershipRepo{}, &fakeRoleRepo{}, time.Now)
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

	mems := &fakeMembershipRepo{memberships: map[memberid.ID]*membership.Membership{m.ID(): m}}
	roles := &fakeRoleRepo{roles: map[role.ID]*role.Role{r1.ID(): r1}}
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

	mems := &fakeMembershipRepo{memberships: map[memberid.ID]*membership.Membership{m.ID(): m}}
	roles := &fakeRoleRepo{roles: map[role.ID]*role.Role{regular.ID(): regular, super.ID(): super}}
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
	res := permissions.NewResolver(&fakeMembershipRepo{}, &fakeRoleRepo{}, time.Now)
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

	mems := &fakeMembershipRepo{memberships: map[memberid.ID]*membership.Membership{m.ID(): m}}
	roles := &fakeRoleRepo{roles: map[role.ID]*role.Role{flat.ID(): flat}}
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
	mems := &fakeMembershipRepo{memberships: map[memberid.ID]*membership.Membership{m.ID(): m}}
	roles := &fakeRoleRepo{roles: map[role.ID]*role.Role{r50.ID(): r50, r20.ID(): r20}}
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
	mems := &fakeMembershipRepo{memberships: map[memberid.ID]*membership.Membership{m.ID(): m}}
	got, err := permissions.NewResolver(mems, &fakeRoleRepo{roles: map[role.ID]*role.Role{}}, time.Now).ResolveAuth(t.Context(), m)
	if err != nil {
		t.Fatalf("ResolveAuth: %v", err)
	}
	if got.Rank != authority.RankNone {
		t.Fatalf("Rank = %d, want RankNone", got.Rank)
	}
}
