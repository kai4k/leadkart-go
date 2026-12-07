package authority_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// identity.users.import is a closed-catalogue name held and conferred only at the Administrator
// tier, which holds it through tenant.admin (plan 2026-12-07, Global Constraints).
func TestCatalogue_UsersImportIsKnownAndAdminTierOnly(t *testing.T) {
	t.Parallel()
	name := permission.IdentityPermissions.Users.Import
	if name != "identity.users.import" {
		t.Fatalf("Users.Import = %q, want identity.users.import", name)
	}
	if !permission.IsKnown(name) {
		t.Error("identity.users.import is not in the catalogue")
	}
	if !authority.IsAdminTierOnly(name) {
		t.Error("identity.users.import is not admin-tier-only")
	}
	if !permission.ImpliedByTenantAdmin(name) {
		t.Error("tenant.admin does not imply identity.users.import")
	}
	if authority.MayHoldAt(authority.RankManager, name) || !authority.MayHoldAt(authority.RankAdmin, name) {
		t.Error("MayHoldAt: want held only at the Administrator tier or above")
	}
}

// TestMayImportMembers: the MayCreateMembers table over identity.users.import.
func TestMayImportMembers(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	holds := []string{p.Users.Import}
	at := func(rank authority.Rank, perms ...string) authority.Actor {
		return mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(40)), TenantID: tA, Rank: rk(rank), EffectivePermissions: perms})
	}
	op := func(perms ...string) authority.Actor {
		return mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: perms})
	}
	var zero authority.Actor
	cases := []decision{
		{"owner holding it", at(authority.RankOwner, holds...).MayImportMembers(tA), nil},
		{"owner through tenant.admin", at(authority.RankOwner, adminEffective()...).MayImportMembers(tA), nil},
		{"administrator holding it", at(authority.RankAdmin, holds...).MayImportMembers(tA), nil},
		{"office administrator at level 10", at(10, holds...).MayImportMembers(tA), nil},
		{"rank 50 holding it", at(authority.RankUser, holds...).MayImportMembers(tA), authority.ErrAdminTierOnly},
		{"manager holding it", at(authority.RankManager, holds...).MayImportMembers(tA), authority.ErrAdminTierOnly},
		{"admin holding only users.create", at(authority.RankAdmin, p.Users.Create).MayImportMembers(tA), authority.ErrNoAuthority},
		{"admin of another tenant", at(authority.RankAdmin, holds...).MayImportMembers(tB), authority.ErrNoAuthority},
		{"member of another tenant", at(authority.RankUser, holds...).MayImportMembers(tB), authority.ErrNoAuthority},
		{"zero actor", zero.MayImportMembers(tA), authority.ErrNoAuthority},
		{"super user in a customer tenant", mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(90)), TenantID: tP, IsSuperUser: true}).MayImportMembers(tA), nil},
		{"operator with platform.users.create in another tenant", op(p.Platform.UsersCreate).MayImportMembers(tA), nil},
		{"operator with platform.users.manage in another tenant", op(p.Platform.UsersManage).MayImportMembers(tA), nil},
		{"operator with neither", op(p.Platform.TenantsView).MayImportMembers(tA), authority.ErrNoAuthority},
		{"impersonation session", mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(93)), TenantID: tA, IsImpersonation: true, EffectivePermissions: adminEffective()}).MayImportMembers(tA), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
	// MayCreateMembers is unchanged: the import permission does not add users one at a time.
	if err := at(authority.RankAdmin, holds...).MayCreateMembers(tA); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("MayCreateMembers with only users.import: err = %v, want ErrNoAuthority", err)
	}
}

// Pre-flight F16: an imported member is not yet activated, but their person is active (no
// credential is not "cannot act"), so they are an eligible reporting manager, as the spec says
// ("an Inactive member may be a reporting manager").
func TestNewImported_ManagerEligibleBeforeActivation(t *testing.T) {
	t.Parallel()
	addr, err := email.New("imported-manager@example.com")
	if err != nil {
		t.Fatal(err)
	}
	p, err := person.NewAwaitingActivation(person.ID(uid(700)), addr, "Ravi", "Kumar", t0)
	if err != nil {
		t.Fatalf("NewAwaitingActivation: %v", err)
	}
	if !p.IsActive() {
		t.Fatal("IsActive() = false for an imported person")
	}
	state := authority.NewPersonState(p.IsActive(), p.IsGloballySuspended())
	if !state.CanAct() {
		t.Fatal("NewPersonState(imported person).CanAct() = false")
	}

	w := newManagerWorld(t)
	m, err := membership.NewImported(membership.ImportedMember{
		ID: membership.ID(uid(701)), PersonID: p.ID(), TenantID: tA, CreatedBy: membership.ID(uid(13)),
		ImportID: uid(702), RoleIDs: []role.ID{w.mgrR.ID()},
	}, t0)
	if err != nil {
		t.Fatalf("NewImported: %v", err)
	}
	mgr, err := authority.MemberOf(m, []*role.Role{w.mgrR}, t0, state)
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	if err := w.admin.MayReplaceManager(w.exec, mgr, nil); err != nil {
		t.Fatalf("an imported, not yet activated manager: err = %v, want nil", err)
	}
}
