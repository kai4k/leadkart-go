package authority_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"strings"
	"testing"
	"time"
)

func TestRankOf_CustomLevelZeroIsNotOwner(t *testing.T) {
	t.Parallel()
	custom := mkRole(1, tA, "Imposter", false, 0, false)
	if got := authority.RankOf([]*role.Role{custom}); got != authority.RankUser {
		t.Fatalf("custom level-0 role: RankOf = %d, want %d (the user tier: only the CompanyOwner system role is rank 0)", got, authority.RankUser)
	}
	owner := mkRole(2, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false)
	if got := authority.RankOf([]*role.Role{owner}); got != authority.RankOwner {
		t.Fatalf("CompanyOwner: RankOf = %d, want 0", got)
	}
}

func TestRank_TierOutOfRangeIsUser(t *testing.T) {
	t.Parallel()
	for _, n := range []int{-1, -100, 100, 1000} {
		if got := authority.Rank(n).Tier(); got != authority.TierUser {
			t.Errorf("Rank(%d).Tier() = %s, want user", n, got)
		}
	}
}

func TestOperator_InOwnTenantFollowsRank(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tP, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tP, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	platformOwner := mkMember(t, 31, tP, true, "", ownerR)
	platformMgr := mkMember(t, 32, tP, true, "", mgrR)
	foreignUser := mkMember(t, 33, tA, true, "", userR)
	op := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(50), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})

	if err := op.MayActOn(platformOwner); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("operator on own-tenant owner: %v, want insufficient rank", err)
	}
	if err := op.MayActOn(platformMgr); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("operator (rank 50) on own-tenant manager: %v, want insufficient rank", err)
	}
	if err := op.MayActOn(foreignUser); err != nil {
		t.Errorf("operator on another tenant's member: %v, want nil", err)
	}
	if err := op.MayApprove(platformOwner, p.Crm.Leads.Read); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("operator approving own-tenant owner: %v, want insufficient rank", err)
	}
	if err := op.MayChangeOverrides(mkMember(t, 35, tP, true, ""), authority.Overrides{Granted: grants(p.Meta.TenantAdmin)}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("operator conferring tenant.admin inside its own tenant: %v, want grant exceeds authority", err)
	}
	if err := op.MayChangeOverrides(foreignUser, authority.Overrides{Granted: grants(p.Meta.TenantAdmin)}); !errors.Is(err, authority.ErrOwnershipAuthorityRequired) {
		t.Errorf("operator conferring tenant.admin in another tenant: %v, want ownership authority required (platform.tenants.ownership)", err)
	}
	if err := op.MayAssignRole(mkMember(t, 34, tP, true, ""), ownerR); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("operator assigning CompanyOwner inside own tenant: %v, want insufficient rank", err)
	}
}

func TestNewActor_CanonicalisesIDsSoSelfRuleHolds(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	self := mkMember(t, 11, tA, true, "", ownerR)
	upper := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(strings.ToUpper(self.ID().String())), TenantID: tenancy.ID(strings.ToUpper(tA.String())),
		Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})
	if err := upper.MayActOn(self); !errors.Is(err, authority.ErrSelfTarget) {
		t.Fatalf("uppercase own membership id: MayActOn(self) = %v, want self target", err)
	}
	if err := upper.MayAssignRole(self, ownerR); !errors.Is(err, authority.ErrSelfTarget) {
		t.Fatalf("uppercase own membership id: MayAssignRole(self) = %v, want self target", err)
	}
	if upper.MembershipID() != self.ID() || upper.TenantID() != tA {
		t.Fatalf("actor ids not canonical: %s / %s", upper.MembershipID(), upper.TenantID())
	}
	for _, bad := range []string{"not-a-uuid", " " + uid(1), uid(1) + "\n", "00000000-0000-0000-0000-000000000000"} {
		if _, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(bad), TenantID: tA}); !errors.Is(err, authority.ErrNoAuthority) {
			t.Errorf("membership id %q accepted: %v", bad, err)
		}
		if _, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(uid(1)), TenantID: tenancy.ID(bad)}); !errors.Is(err, authority.ErrNoAuthority) {
			t.Errorf("tenant id %q accepted: %v", bad, err)
		}
	}
}

func TestNewActor_ExpandsTenantAdmin(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	a := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(1)), TenantID: tA, Rank: rk(authority.RankAdmin),
		EffectivePermissions: []string{p.Meta.TenantAdmin}})
	if err := a.MayChangeOverrides(mkMember(t, 18, tA, true, ""), authority.Overrides{Granted: grants(p.Crm.Leads.ReadAll)}); err != nil {
		t.Fatalf("admin holding only tenant.admin may not confer read_all: %v", err)
	}
}

func TestMayChangeOverrides_UnknownAndEmptyRefusedForEveryone(t *testing.T) {
	t.Parallel()
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, Rank: rk(authority.RankOwner), IsSuperUser: true})
	admin := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(13)), TenantID: tA, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	target := mkMember(t, 18, tA, true, "")
	for _, who := range []authority.Actor{super, admin} {
		for _, name := range []string{"", "not.a.permission"} {
			if err := who.MayChangeOverrides(target, authority.Overrides{Granted: grants(name)}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
				t.Errorf("name %q: %v, want grant exceeds authority", name, err)
			}
		}
	}
}

func TestMayAssignRole_RoleTenantMustMatchTargetForEveryone(t *testing.T) {
	t.Parallel()
	userR := mkRole(5, tB, "Exec", false, 50, false)
	target := mkMember(t, 18, tA, true, "")
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, Rank: rk(authority.RankOwner), IsSuperUser: true})
	if err := super.MayAssignRole(target, userR); !errors.Is(err, authority.ErrNoAuthority) {
		t.Fatalf("super assigning another tenant's role: %v, want no authority", err)
	}
}

// g2nActors are the five actors that may be in front of a company member: a company owner, an operator
// with both manage names, a platform super user, an impersonation session and a company actor holding the fact.
func g2nActors(t *testing.T) map[string]authority.Actor {
	t.Helper()
	p := permission.IdentityPermissions
	owner, _ := companyOwnerActor(t, false)
	withFact, _ := companyOwnerActor(t, true)
	return map[string]authority.Actor{
		"company owner": owner,
		"operator": mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true,
			EffectivePermissions: []string{p.Platform.UsersManage, p.Platform.RolesManage}}),
		"super user": mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true}),
		"impersonation": mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(92)), TenantID: tA, IsImpersonation: true,
			EffectivePermissions: []string{p.Meta.TenantAdmin}}),
		"company actor with the fact": withFact,
	}
}

// G2n S1: a managed name newly put on a company member's REVOKED list is a conferral (refused like a
// grant); taking a stale one off is a removal and is never refused.
func TestPlatformManagedNames_RevokedListInACompany(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	clean := mkMember(t, 18, tA, true, "", userR)
	stale := mkMemberOv(t, 19, tA, nil, []string{p.Roles.Update}, userR)
	for name, a := range g2nActors(t) {
		for _, n := range []string{p.Roles.Create, p.Roles.Update, p.Roles.Manage} {
			if err := a.MayChangeOverrides(clean, authority.Overrides{Revoked: []string{n}}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
				t.Errorf("%s adds %s to a company member's revoked list: %v, want ErrGrantExceedsAuthority", name, n, err)
			}
		}
		if err := a.MayChangeOverrides(stale, authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}}); err != nil {
			t.Errorf("%s clears a stale managed revoke: %v, want nil", name, err)
		}
		// an ordinary revoke is unaffected
		if err := a.MayChangeOverrides(clean, authority.Overrides{Revoked: []string{p.Crm.Leads.Read}}); name == "company owner" && err != nil {
			t.Errorf("%s revokes an ordinary name: %v", name, err)
		}
	}
}

// G2n M1: inside the platform tenant the names are real authority: removing one still needs the ceiling.
func TestPlatformManagedNames_RemovalInThePlatformTenantNeedsTheCeiling(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	// a platform-tenant administrator holding neither managed name (no role fact)
	admin, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(uid(95)), TenantID: tP, Rank: rk(authority.RankAdmin), IsPlatformOperator: true,
		EffectivePermissions: []string{p.Roles.Revoke, p.Users.UpdatePermissions}})
	if err != nil {
		t.Fatalf("NewActor: %v", err)
	}
	owner := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(96)), TenantID: tP, Rank: rk(authority.RankOwner), IsPlatformOperator: true,
		EffectivePermissions: []string{p.Meta.TenantAdmin, p.Platform.RolesManage, p.Roles.Update, p.Roles.Manage}})
	carrying := mkRole(61, tP, "Platform Carrier", false, 60, false, p.Roles.Update)
	holder := mkMember(t, 62, tP, true, "", carrying)
	withGrant := mkMemberOv(t, 63, tP, []membership.GrantedOverride{permanent(p.Roles.Manage)}, nil)
	clean := mkMember(t, 64, tP, true, "")
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"admin without the fact revokes a role carrying a managed name", admin.MayRevokeRole(holder, carrying, nil), authority.ErrGrantExceedsAuthority},
		{"admin without the fact removes a managed override", admin.MayChangeOverrides(withGrant, authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}}), authority.ErrGrantExceedsAuthority},
		{"admin without the fact revokes a managed name", admin.MayChangeOverrides(clean, authority.Overrides{Revoked: []string{p.Roles.Update}}), authority.ErrGrantExceedsAuthority},
		{"platform owner holding the names removes a managed override", owner.MayChangeOverrides(withGrant, authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}}), nil},
		{"platform owner revokes a role carrying a managed name", owner.MayRevokeRole(holder, carrying, nil), nil},
	} {
		if !errors.Is(tc.err, tc.want) && (tc.want != nil || tc.err != nil) {
			t.Errorf("%s: %v, want %v", tc.name, tc.err, tc.want)
		}
	}
}

// G2n S2: reactivating a role in the platform tenant needs the actor to hold the managed names it confers.
func TestMayReactivateRole_ActorMustHoldTheManagedNames(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	updOnly := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(97)), TenantID: tP, Rank: rk(authority.RankOwner), IsPlatformOperator: true,
		EffectivePermissions: []string{p.Roles.Update}})
	carrying := mkRole(65, tP, "Platform Manage Carrier", false, 60, false, p.Roles.Manage)
	if err := updOnly.MayReactivateRole(carrying, authority.RoleHolders{}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("actor holding only identity.roles.update reactivates a role carrying identity.roles.manage: %v, want ErrGrantExceedsAuthority", err)
	}
}

// G2o B1: "is the target the platform tenant?" is decided by the TARGET tenant, never by who the actor
// is. In the platform tenant a managed name is real authority: lifting a managed revoke confers it.
func TestPlatformManagedNames_PlatformTenantIsDecidedByTheTarget(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	staff := mkMemberOv(t, 71, tP, nil, []string{p.Roles.Manage})
	lift := authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}}

	// an impersonation session whose token names the platform tenant (G2n review B1)
	imp := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(72)), TenantID: tP, IsImpersonation: true,
		PlatformTenantID: tP, EffectivePermissions: []string{p.Meta.TenantAdmin}})
	// a company super user acting in the platform tenant (G2n review m4)
	coSuper := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(73)), TenantID: tA, IsSuperUser: true, PlatformTenantID: tP})
	// the same two against a company: stale revokes stay liftable there
	companyStale := mkMemberOv(t, 74, tA, nil, []string{p.Roles.Manage})

	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"impersonation in the platform tenant cannot lift a managed revoke", imp.MayChangeOverrides(staff, lift), authority.ErrGrantExceedsAuthority},
		{"company super user in the platform tenant cannot lift a managed revoke", coSuper.MayChangeOverrides(staff, lift), authority.ErrGrantExceedsAuthority},
		{"company super user in a company lifts a stale managed revoke", coSuper.MayChangeOverrides(companyStale, lift), nil},
	} {
		if !errors.Is(tc.err, tc.want) && (tc.want != nil || tc.err != nil) {
			t.Errorf("%s: %v, want %v", tc.name, tc.err, tc.want)
		}
	}
	impCompany := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(75)), TenantID: tA, IsImpersonation: true,
		EffectivePermissions: []string{p.Meta.TenantAdmin}})
	if err := impCompany.MayChangeOverrides(companyStale, lift); err != nil {
		t.Errorf("impersonation in a company lifts a stale managed revoke: %v, want nil", err)
	}
}

// G2n m1: keeping a stale managed revoke while changing another override is not a conferral.
func TestPlatformManagedNames_KeepingAStaleRevokeWhileEditingOthers(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	stale := mkMemberOv(t, 76, tA, nil, []string{p.Roles.Update})
	keep := authority.Overrides{Granted: []authority.Override{{Name: p.Crm.Leads.Read}}, Revoked: []string{p.Roles.Update}}
	owner, _ := companyOwnerActor(t, false)
	if err := owner.MayChangeOverrides(stale, keep); err != nil {
		t.Errorf("owner keeps a stale managed revoke and grants crm.leads.read: %v, want nil", err)
	}
}

// G2n m2: in the platform tenant a holder of identity.roles.manage only through a time-bound grant
// cannot lift a colleague's managed revoke (that would make the name permanent for the colleague).
func TestPlatformManagedNames_TimedHolderCannotLiftInThePlatformTenant(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	id := memberid.ID(uid(77))
	owner := mkActor(t, authority.ActorInput{MembershipID: id, TenantID: tP, Rank: rk(authority.RankOwner), IsPlatformOperator: true, MayManageRoles: true,
		EffectivePermissions: []string{p.Users.UpdatePermissions, p.Platform.RolesManage, p.Roles.Update, p.Roles.Manage}})
	ownerR := mkRole(79, tP, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	userR := mkRole(80, tP, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	fresh := mkMemberOv(t, 77, tP, []membership.GrantedOverride{{Permission: permission.FromConstant(p.Roles.Manage), ExpiresAt: t0.Add(48 * time.Hour)}}, nil, ownerR)
	timed := owner.NarrowedBy(fresh, []string{p.Users.UpdatePermissions, p.Platform.RolesManage, p.Roles.Update, p.Roles.Manage},
		[]string{p.Users.UpdatePermissions, p.Platform.RolesManage, p.Roles.Update})
	colleague := mkMemberOv(t, 78, tP, nil, []string{p.Roles.Manage}, userR)
	if err := timed.MayChangeOverrides(colleague, authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("timed holder lifts a colleague's managed revoke in the platform tenant: %v, want ErrGrantExceedsAuthority", err)
	}
}

// G2p n4: with no platform tenant id known (the empty id), no tenant is the platform tenant: the
// company rule applies everywhere, the platform tenant included.
func TestPlatformManagedNames_UnknownPlatformTenantIsTreatedAsACompany(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	staff := mkMemberOv(t, 81, tP, nil, []string{p.Roles.Manage})
	lift := authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}}

	unknown := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(82)), TenantID: tA, IsSuperUser: true})
	if got := unknown.PlatformTenantID(); got != "" {
		t.Fatalf("PlatformTenantID = %q, want empty", got)
	}
	if err := unknown.MayChangeOverrides(staff, lift); err != nil {
		t.Errorf("unknown platform tenant, lift in tP: %v, want the company rule (nil)", err)
	}

	known := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(83)), TenantID: tA, IsSuperUser: true, PlatformTenantID: tP})
	if err := known.MayChangeOverrides(staff, lift); err == nil {
		t.Error("known platform tenant, lift in tP: nil, want a refusal")
	}
}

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
		return mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(40)), TenantID: tA, Rank: rk(rank), EffectivePermissions: perms})
	}
	op := func(perms ...string) authority.Actor {
		return mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: perms})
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
		{"super user in a customer tenant", mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true}).MayImportMembers(tA), nil},
		{"operator with platform.users.create in another tenant", op(p.Platform.UsersCreate).MayImportMembers(tA), nil},
		{"operator with platform.users.manage in another tenant", op(p.Platform.UsersManage).MayImportMembers(tA), nil},
		{"operator with neither", op(p.Platform.TenantsView).MayImportMembers(tA), authority.ErrNoAuthority},
		{"impersonation session", mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(93)), TenantID: tA, IsImpersonation: true, EffectivePermissions: adminEffective()}).MayImportMembers(tA), nil},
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
		ID: memberid.ID(uid(701)), PersonID: p.ID(), TenantID: tA, CreatedBy: memberid.ID(uid(13)),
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

// Hierarchy round 4 (ADR 0069 R3 amendment): the cross-tenant operator exemption
// covers day-to-day repair, not who OWNS a customer tenant. Changing ownership
// from outside needs a super user or platform.tenants.ownership: assigning or
// revoking the Company Owner role, conferring or removing tenant.admin (by
// role or by override), and deactivating an owner. Everything else the
// exemption allows stays allowed.

type ownershipWorld struct {
	ownerR, adminR, execR, leadsR          *role.Role
	owner1, owner2, admin, exec, tenantAdm authority.Member
	opManage, opRoles, opOwn, super        authority.Actor
	opPlatformNoOwnership                  authority.Actor
	opNoExemption, tenantOwner             authority.Actor
}

func newOwnershipWorld(t *testing.T) ownershipWorld {
	t.Helper()
	p := permission.IdentityPermissions
	w := ownershipWorld{}
	w.ownerR = mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	w.adminR = mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	w.execR = mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false, p.Crm.Leads.Read)
	w.leadsR = mkRole(6, tA, "Lead Router", false, 40, false, p.Crm.Leads.Assign)
	w.owner1 = mkMember(t, 11, tA, true, "", w.ownerR)
	w.owner2 = mkMember(t, 12, tA, true, "", w.ownerR)
	w.admin = mkMember(t, 13, tA, true, "", w.adminR)
	w.exec = mkMember(t, 14, tA, true, "", w.execR)
	w.tenantAdm = memberWithTenantAdminOverride(t, 15)
	op := func(n int, perms ...string) authority.Actor {
		return mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(n)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: perms})
	}
	w.opManage = op(91, p.Platform.UsersManage)
	w.opRoles = op(92, p.Platform.RolesManage)
	w.opOwn = op(93, p.Platform.UsersManage, p.Platform.RolesManage, p.Platform.TenantsOwnership)
	w.opNoExemption = op(94, p.Platform.TenantsView)
	w.super = mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, Rank: rk(authority.RankOwner), IsSuperUser: true})
	// A super user that also carries the operator flags is still just a super user.
	w.opPlatformNoOwnership = mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(95)), TenantID: tP, Rank: rk(authority.RankOwner), IsSuperUser: true,
		IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	w.tenantOwner = mkActor(t, authority.ActorInput{MembershipID: w.owner1.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})
	return w
}

func TestOwnership_ExemptOperatorNeedsTheOwnershipPermission(t *testing.T) {
	t.Parallel()
	w := newOwnershipWorld(t)
	p := permission.IdentityPermissions
	grantAdmin := authority.Overrides{Granted: []authority.Override{{Name: p.Meta.TenantAdmin}}, Revoked: []string{}}
	type action struct {
		name string
		do   func(a authority.Actor) error
	}
	gated := []action{
		{"assign Company Owner", func(a authority.Actor) error { return a.MayAssignRole(w.exec, w.ownerR) }},
		{"revoke Company Owner (another owner remains)", func(a authority.Actor) error {
			return a.MayRevokeRole(w.owner1, w.ownerR, []authority.Member{w.owner1, w.owner2})
		}},
		{"assign Administrator (carries tenant.admin)", func(a authority.Actor) error { return a.MayAssignRole(w.exec, w.adminR) }},
		{"revoke Administrator (carries tenant.admin)", func(a authority.Actor) error { return a.MayRevokeRole(w.admin, w.adminR, nil) }},
		{"confer tenant.admin by override", func(a authority.Actor) error { return a.MayChangeOverrides(w.exec, grantAdmin) }},
		{"remove tenant.admin by override", func(a authority.Actor) error {
			return a.MayChangeOverrides(w.tenantAdm, authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}})
		}},
		{"deactivate an owner (another owner remains)", func(a authority.Actor) error {
			return a.MayDeactivate(w.owner1, []authority.Member{w.owner1, w.owner2})
		}},
		{"grant tenant.admin to a role", func(a authority.Actor) error {
			return a.MayGrantRolePermission(w.leadsR, p.Meta.TenantAdmin, authority.RoleHolders{})
		}},
		{"replace a role's permissions with tenant.admin", func(a authority.Actor) error {
			return a.MayReplaceRolePermissions(w.leadsR, []string{p.Meta.TenantAdmin}, authority.RoleHolders{})
		}},
		{"revoke tenant.admin from the Administrator role", func(a authority.Actor) error {
			return a.MayRevokeRolePermission(mkRole(7, tA, "Custom Admin", false, 30, false, p.Meta.TenantAdmin), p.Meta.TenantAdmin, authority.RoleHolders{})
		}},
		{"create a role carrying tenant.admin", func(a authority.Actor) error { return a.MayCreateRole(tA, 30, []string{p.Meta.TenantAdmin}, nil) }},
	}
	// A role WRITE needs platform.roles.manage in a company (G2m M1), so an operator holding only
	// platform.users.manage is refused before the ownership gate is reached.
	roleWrite := map[string]bool{
		"grant tenant.admin to a role":                    true,
		"replace a role's permissions with tenant.admin":  true,
		"revoke tenant.admin from the Administrator role": true,
		"create a role carrying tenant.admin":             true,
	}
	for _, c := range gated {
		for who, a := range map[string]authority.Actor{"users.manage only": w.opManage, "roles.manage only": w.opRoles} {
			want := authority.ErrOwnershipAuthorityRequired
			if roleWrite[c.name] && who == "users.manage only" {
				want = authority.ErrNoAuthority
			}
			if err := c.do(a); !errors.Is(err, want) {
				t.Errorf("%s, operator with %s: %v, want %v", c.name, who, err, want)
			}
		}
		if err := c.do(w.opOwn); err != nil {
			t.Errorf("%s, operator with platform.tenants.ownership: %v, want allowed", c.name, err)
		}
		if err := c.do(w.super); err != nil {
			t.Errorf("%s, super user: %v, want allowed", c.name, err)
		}
		if err := c.do(w.opPlatformNoOwnership); err != nil {
			t.Errorf("%s, super user carrying operator flags: %v, want allowed (a super user is not an exempt operator)", c.name, err)
		}
	}
}

func TestOwnership_EverythingElseTheExemptionAllowsStays(t *testing.T) {
	t.Parallel()
	w := newOwnershipWorld(t)
	p := permission.IdentityPermissions
	for name, err := range map[string]error{
		"assign a day-to-day role": w.opManage.MayAssignRole(w.exec, w.leadsR),
		"revoke a day-to-day role": w.opRoles.MayRevokeRole(w.exec, w.execR, nil),
		"change non-ownership overrides": w.opManage.MayChangeOverrides(w.exec, authority.Overrides{
			Granted: []authority.Override{{Name: p.Crm.Leads.Read}}, Revoked: []string{}}),
		"deactivate a non-owner":               w.opManage.MayDeactivate(w.exec, nil),
		"deactivate an Administrator":          w.opManage.MayDeactivate(w.admin, nil),
		"reactivate-class act-on an owner":     w.opManage.MayActOn(w.owner1),
		"create a role without tenant.admin":   w.opRoles.MayCreateRole(tA, 30, []string{p.Crm.Leads.Read}, nil),
		"grant a day-to-day role permission":   w.opRoles.MayGrantRolePermission(w.leadsR, p.Crm.Leads.Read, authority.RoleHolders{}),
		"clear a manager":                      w.opManage.MayClearManager(w.exec, nil),
		"delete a role without tenant.admin":   w.opRoles.MayDeactivateRole(w.leadsR, authority.RoleHolders{}),
		"approve-class: act on the sole owner": w.opManage.MayActOn(w.owner1),
	} {
		if err != nil {
			t.Errorf("%s: %v, want allowed (the exemption is unchanged outside ownership)", name, err)
		}
	}
}

func TestOwnership_OnlyTheExemptOperatorIsGated(t *testing.T) {
	t.Parallel()
	w := newOwnershipWorld(t)
	// A tenant's own owner confers tenant.admin and assigns Company Owner as before.
	if err := w.tenantOwner.MayAssignRole(w.exec, w.ownerR); err != nil {
		t.Errorf("own-tenant owner assigns Company Owner: %v", err)
	}
	if err := w.tenantOwner.MayChangeOverrides(w.exec, authority.Overrides{Granted: []authority.Override{{Name: permission.IdentityPermissions.Meta.TenantAdmin}}, Revoked: []string{}}); err != nil {
		t.Errorf("own-tenant owner confers tenant.admin: %v", err)
	}
	// An operator inside its OWN tenant is not exempt: rank applies, not the ownership gate.
	own := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(96)), TenantID: tA, Rank: rk(authority.RankNone), IsPlatformOperator: true,
		EffectivePermissions: []string{permission.IdentityPermissions.Platform.UsersManage}})
	err := own.MayAssignRole(w.exec, w.ownerR)
	if errors.Is(err, authority.ErrOwnershipAuthorityRequired) || !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("operator in its own tenant: %v, want ErrInsufficientRank (rank, not the ownership gate)", err)
	}
	// A cross-tenant caller with no exemption is refused by the existing rules, not by this gate.
	if err := w.opNoExemption.MayAssignRole(w.exec, w.ownerR); errors.Is(err, authority.ErrOwnershipAuthorityRequired) || err == nil {
		t.Errorf("operator without an exemption permission: %v, want the existing refusal", err)
	}
}

// memberWithTenantAdminOverride is a roleless member of tA holding tenant.admin
// by a permanent override.
func memberWithTenantAdminOverride(t *testing.T, n int) authority.Member {
	t.Helper()
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(n)), PersonID: person.ID(uid(n + 500)), TenantID: tA,
		Status: membership.StatusActive, JoinedAt: t0,
		GrantedPermissions: []membership.GrantedOverride{{Permission: permission.FromConstant(permission.IdentityPermissions.Meta.TenantAdmin)}}})
	out, err := authority.MemberOf(m, nil, t0, activePerson())
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	return out
}

// The Company Owner role is gated by its identity, not only by the tenant.admin
// it normally carries: a Company Owner role row that lost its permissions is
// still the ownership role.
func TestOwnership_CompanyOwnerRoleIsGatedByIdentity(t *testing.T) {
	t.Parallel()
	w := newOwnershipWorld(t)
	bareOwnerR := mkRole(8, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false)
	if err := w.opManage.MayAssignRole(w.exec, bareOwnerR); !errors.Is(err, authority.ErrOwnershipAuthorityRequired) {
		t.Errorf("assign a permissionless Company Owner role: %v, want ErrOwnershipAuthorityRequired", err)
	}
	if err := w.opOwn.MayAssignRole(w.exec, bareOwnerR); err != nil {
		t.Errorf("with platform.tenants.ownership: %v, want allowed", err)
	}
}

// Review FA-I4: the store counts the approver queue with the rank half of MayDeny, so the floor
// must be exactly that half. For every actor and every requester rank: when the floor binds, a
// requester at or above it (numerically <= floor) is refused for rank and one below it is never
// refused for rank; when it does not bind (an exempt actor), rank never refuses.
func TestRequesterRankFloor_IsTheRankHalfOfMayDeny(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	strayZero := mkRole(6, tA, "Stray zero", false, 0, false) // levelOf ranks it as the user tier
	lastR := mkRole(7, tA, "Last", false, 99, false)

	owner := actorOf(t, mkMember(t, 11, tA, true, "", ownerR), authority.RankOwner, adminEffective()...)
	admin := actorOf(t, mkMember(t, 13, tA, true, "", adminR), authority.RankAdmin)
	mgrID := memberid.ID(uid(15))
	mgr := actorOf(t, mkMember(t, 15, tA, true, "", mgrR), authority.RankManager, p.Roles.Approve)
	last := actorOf(t, mkMember(t, 17, tA, true, "", lastR), authority.RankNone, p.Roles.Approve)
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	op := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	opHome := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(92)), TenantID: tA, Rank: rk(authority.RankManager), IsPlatformOperator: true, EffectivePermissions: []string{p.Roles.Approve}})

	// every requester reports to the manager, so only rank (and, for the manager, the link) decides
	requesters := map[string]authority.Member{
		"owner":            mkMember(t, 31, tA, true, mgrID, ownerR),
		"admin":            mkMember(t, 32, tA, true, mgrID, adminR),
		"manager":          mkMember(t, 33, tA, true, mgrID, mgrR),
		"user":             mkMember(t, 34, tA, true, mgrID, userR),
		"stray level zero": mkMember(t, 35, tA, true, mgrID, strayZero),
		"no live role":     mkMember(t, 36, tA, true, mgrID),
		"inactive user":    mkMember(t, 37, tA, false, mgrID, userR),
		"level 99":         mkMember(t, 38, tA, true, mgrID, lastR),
	}
	for name, c := range map[string]struct {
		a         authority.Actor
		floor     authority.Rank
		bound     bool
		tenantArg tenancy.ID
	}{
		"owner":                                {owner, authority.RankOwner, true, tA},
		"admin":                                {admin, authority.RankAdmin, true, tA},
		"manager":                              {mgr, authority.RankManager, true, tA},
		"a decider at the last level":          {last, authority.RankNone, true, tA},
		"super user in a customer tenant":      {super, 0, false, tA},
		"exempt operator in another tenant":    {op, 0, false, tA},
		"operator in their own tenant (ranks)": {opHome, authority.RankManager, true, tA},
		"zero actor (nobody)":                  {authority.Actor{}, authority.RankNone, true, tA},
	} {
		floor, bound := c.a.RequesterRankFloor(c.tenantArg)
		if bound != c.bound || (bound && floor != c.floor) {
			t.Errorf("%s: RequesterRankFloor = (%d, %v), want (%d, %v)", name, floor, bound, c.floor, c.bound)
			continue
		}
		for rname, req := range requesters {
			err := c.a.MayDeny(req)
			rankRefused := errors.Is(err, authority.ErrInsufficientRank)
			switch {
			case !c.a.Valid():
				if err == nil {
					t.Errorf("%s / %s: the zero actor decided", name, rname)
				}
			case !bound && rankRefused:
				t.Errorf("%s / %s: rank refused an actor the floor says rank does not bind: %v", name, rname, err)
			case bound && req.Rank() <= floor && err == nil:
				t.Errorf("%s / %s: rank %d is not below the floor %d, yet MayDeny accepts", name, rname, req.Rank(), floor)
			case bound && req.Rank() > floor && rankRefused:
				t.Errorf("%s / %s: rank %d is below the floor %d, yet MayDeny refuses for rank: %v", name, rname, req.Rank(), floor, err)
			}
		}
	}
}

// memberWithOverrideGrant is a tA member holding name as a permanent override.
func memberWithOverrideGrant(t *testing.T, n int, name string) authority.Member {
	t.Helper()
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(n)), PersonID: person.ID(uid(n + 500)), TenantID: tA,
		Status: membership.StatusActive, JoinedAt: t0,
		GrantedPermissions: []membership.GrantedOverride{{Permission: permission.FromConstant(name)}}})
	out, err := authority.MemberOf(m, nil, t0, activePerson())
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	return out
}

// G2m S1a: no LeadKart actor puts a platform-managed name on a company role or member; inside the
// platform tenant it stays possible for an actor holding the platform role fact.
func TestPlatformManagedNames_NeverConferredOutsideThePlatformTenant(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	rm := []string{p.Platform.UsersManage, p.Platform.RolesManage}
	operator := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true,
		EffectivePermissions: rm, MayManageRoles: true})
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true, MayManageRoles: true})
	impersonation := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(92)), TenantID: tA, IsImpersonation: true,
		EffectivePermissions: []string{p.Meta.TenantAdmin}, MayManageRoles: true})
	companyWithFact, _ := companyOwnerActor(t, true)

	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	user := mkMember(t, 18, tA, true, "", userR)
	custom := mkRole(40, tA, "Custom", false, 60, false)
	carrying := mkRole(42, tA, "Carries a managed name", false, 60, false, p.Roles.Update)
	h := authority.RoleHolders{}
	for name, a := range map[string]authority.Actor{"operator": operator, "super user": super, "impersonation": impersonation, "company actor with the fact": companyWithFact} {
		for _, n := range []string{p.Roles.Create, p.Roles.Update, p.Roles.Manage} {
			cases := []decision{
				{name + " creates a company role carrying " + n, a.MayCreateRole(tA, 60, []string{n}, nil), authority.ErrGrantExceedsAuthority},
				{name + " grants " + n + " to a company role", a.MayGrantRolePermission(custom, n, h), authority.ErrGrantExceedsAuthority},
				{name + " replaces a company role's permissions with " + n, a.MayReplaceRolePermissions(custom, []string{n}, h), authority.ErrGrantExceedsAuthority},
				{name + " grants " + n + " to a company member by override", a.MayChangeOverrides(user, authority.Overrides{Granted: []authority.Override{{Name: n}}}), authority.ErrGrantExceedsAuthority},
			}
			for _, m := range mismatches(cases) {
				t.Error(m)
			}
		}
		if err := a.MayAssignRole(user, carrying); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
			t.Errorf("%s assigns a company role carrying identity.roles.update: %v, want ErrGrantExceedsAuthority", name, err)
		}
		if err := a.MayReactivateRole(carrying, h); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
			t.Errorf("%s reactivates a company role carrying identity.roles.update: %v, want ErrGrantExceedsAuthority", name, err)
		}
	}

	// The platform tenant is unaffected: its owner (a platform actor with the fact) manages its roles.
	ownerR := mkRole(51, tP, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	pOwner := mkMember(t, 61, tP, true, "", ownerR)
	pOwnerActor := mkActor(t, authority.ActorInput{MembershipID: pOwner.ID(), TenantID: tP, Rank: rk(authority.RankOwner), IsPlatformOperator: true,
		EffectivePermissions: []string{p.Meta.TenantAdmin, p.Platform.RolesManage}, MayManageRoles: true})
	if err := pOwnerActor.MayCreateRole(tP, 60, []string{p.Roles.Update}, nil); err != nil {
		t.Errorf("the platform owner creates a platform role carrying identity.roles.update: %v", err)
	}
}

// G2m S1b: an inert managed name is always removable, by a company owner who does not hold it.
func TestPlatformManagedNames_AlwaysRemovable(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	owner, _ := companyOwnerActor(t, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	carrying := mkRole(42, tA, "Carries a managed name", false, 60, false, p.Roles.Update, p.Crm.Leads.Read)
	user := mkMember(t, 18, tA, true, "", userR, carrying)
	withOverride := memberWithOverrideGrant(t, 19, p.Roles.Manage)
	cases := []decision{
		{"owner revokes a role carrying a managed name", owner.MayRevokeRole(user, carrying, nil), nil},
		{"owner removes a managed-name override", owner.MayChangeOverrides(withOverride, authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}}), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
	// Removing is not conferring: the ordinary ceiling still applies to every other name.
	unheld := mkRole(43, tA, "Carries an unheld name", false, 60, false, p.Roles.Update, p.Crm.Leads.Assign)
	if err := owner.MayRevokeRole(user, unheld, nil); err != nil {
		// the owner holds every tenant.admin-implied name, so this must pass too
		t.Errorf("owner revokes a role with an ordinary name and a managed name: %v", err)
	}
}

// G2m M1: the role-write fact is decided for the TARGET tenant. A platform-tenant actor holding
// platform.users.manage only is exempt in a company, yet may not write its roles.
func TestRoleWrites_FactIsDecidedPerTargetTenant(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	usersOnly := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankOwner), IsPlatformOperator: true,
		EffectivePermissions: []string{p.Meta.TenantAdmin, p.Platform.UsersManage}, MayManageRoles: true})
	withRoles := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(92)), TenantID: tP, Rank: rk(authority.RankOwner), IsPlatformOperator: true,
		EffectivePermissions: []string{p.Meta.TenantAdmin, p.Platform.UsersManage, p.Platform.RolesManage}, MayManageRoles: true})
	custom := mkRole(40, tA, "Custom", false, 60, false, p.Crm.Leads.Read)
	ownTenant := mkRole(44, tP, "Platform Custom", false, 60, false)
	h := authority.RoleHolders{}
	cases := []decision{
		{"users.manage only creates a company role", usersOnly.MayCreateRole(tA, 60, []string{p.Crm.Leads.Read}, nil), authority.ErrNoAuthority},
		{"users.manage only edits a company role", usersOnly.MayEditRole(custom, 55, h), authority.ErrNoAuthority},
		{"users.manage only edits a role of its own tenant", usersOnly.MayEditRole(ownTenant, 55, h), nil},
		{"roles.manage creates a company role", withRoles.MayCreateRole(tA, 60, []string{p.Crm.Leads.Read}, nil), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// G2m M2: the managed-name rule carries the decision for actors whose ordinary ceiling would say yes
// without the fact: a company super-admin role and an exempt operator without the fact.
func TestPlatformManagedNames_RuleHoldsWhereTheCeilingWouldPass(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	user := mkMember(t, 18, tA, true, "", userR)
	grant := authority.Overrides{Granted: []authority.Override{{Name: p.Roles.Update}}}
	// Built with NewActor (mkActor forces the fact on): both lack the fact.
	noFact := func(in authority.ActorInput) authority.Actor {
		a, err := authority.NewActor(in)
		if err != nil {
			t.Fatalf("NewActor: %v", err)
		}
		return a
	}
	companySuper := noFact(authority.ActorInput{MembershipID: memberid.ID(uid(93)), TenantID: tA, IsSuperUser: true})
	usersOnlyOperator := noFact(authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true,
		EffectivePermissions: []string{p.Platform.UsersManage}})
	for name, a := range map[string]authority.Actor{"a company super-admin role": companySuper, "an operator holding only platform.users.manage": usersOnlyOperator} {
		if err := a.MayChangeOverrides(user, grant); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
			t.Errorf("%s confers identity.roles.update by override: %v, want ErrGrantExceedsAuthority", name, err)
		}
	}
}

// Owner ruling 2026-11-25 (ADR 0073 addendum), carried in the domain: creating, editing and deleting a
// role is LeadKart platform authority. The actor carries that as a fact; every role-writing decision
// refuses without it, whatever else the actor holds, and the three names cannot be conferred or
// requested by anyone without it.

func companyOwnerActor(t *testing.T, manage bool) (authority.Actor, authority.Member) {
	t.Helper()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	a, err := authority.NewActor(authority.ActorInput{MembershipID: owner.ID(), TenantID: tA, Rank: rk(authority.RankOwner),
		EffectivePermissions: []string{p.Meta.TenantAdmin}, MayManageRoles: manage})
	if err != nil {
		t.Fatalf("NewActor: %v", err)
	}
	return a, owner
}

func TestRoleWrites_RefusedInTheDomainWithoutPlatformAuthority(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	custom := mkRole(40, tA, "Custom", false, 60, false, p.Crm.Leads.Read)
	parent := mkRole(41, tA, "Parent", false, 40, false)
	for _, tc := range []struct {
		name   string
		manage bool
		want   error
	}{
		{"a company owner", false, authority.ErrNoAuthority},
		{"platform authority", true, nil},
	} {
		a, _ := companyOwnerActor(t, tc.manage)
		h := authority.RoleHolders{}
		cases := []decision{
			{tc.name + " creates", a.MayCreateRole(tA, 60, []string{p.Crm.Leads.Read}, nil), tc.want},
			{tc.name + " edits", a.MayEditRole(custom, 55, h), tc.want},
			{tc.name + " replaces permissions", a.MayReplaceRolePermissions(custom, []string{p.Crm.Leads.Read}, h), tc.want},
			{tc.name + " grants", a.MayGrantRolePermission(custom, p.Crm.Leads.Read, h), tc.want},
			{tc.name + " revokes", a.MayRevokeRolePermission(custom, p.Crm.Leads.Read, h), tc.want},
			{tc.name + " deactivates", a.MayDeactivateRole(custom, h), tc.want},
			{tc.name + " reactivates", a.MayReactivateRole(custom, h), tc.want},
			{tc.name + " re-parents", a.MaySetRoleParent(custom, parent), tc.want},
		}
		for _, m := range mismatches(cases) {
			t.Error(m)
		}
	}
	if z := (authority.Actor{}); z.MayManageRoles() {
		t.Error("the zero actor may manage roles")
	}
}

func TestPlatformManagedRoleNames_CannotBeConferredOrRequestedByACompany(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	owner, _ := companyOwnerActor(t, false)
	opActor, _ := companyOwnerActor(t, true)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	user := mkMember(t, 18, tA, true, "", userR)
	holdsNames := mkRole(42, tA, "Holds roles power", false, 60, false, p.Roles.Update)
	for _, n := range []string{p.Roles.Create, p.Roles.Update, p.Roles.Manage} {
		if permission.IsRequestable(n) {
			t.Errorf("%s is requestable", n)
		}
		cases := []decision{
			{"owner grants " + n + " by override", owner.MayChangeOverrides(user, authority.Overrides{Granted: []authority.Override{{Name: n}}}), authority.ErrGrantExceedsAuthority},
			{"owner approves a request for " + n, owner.MayApprove(user, n), authority.ErrGrantExceedsAuthority},
		}
		for _, m := range mismatches(cases) {
			t.Error(m)
		}
	}
	// A role that already carries a managed name cannot be assigned by a company either.
	if err := owner.MayAssignRole(user, holdsNames); err == nil {
		t.Error("a company owner assigns a role carrying identity.roles.update")
	}
	// Even the platform fact does not put the names on a COMPANY member (G2m S1a): they are inert there.
	if err := opActor.MayChangeOverrides(user, authority.Overrides{Granted: []authority.Override{{Name: p.Roles.Update}}}); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("a company actor with the platform fact grants identity.roles.update to a company member: %v, want ErrGrantExceedsAuthority", err)
	}
	// Ordinary names are unaffected for the company owner.
	if err := owner.MayChangeOverrides(user, authority.Overrides{Granted: []authority.Override{{Name: p.Crm.Leads.Assign}}}); err != nil {
		t.Errorf("owner grants an ordinary permission by override: %v", err)
	}
}

// r5World is the cast of the hierarchy round 5 rules: a custom level-30 role C
// that several kinds of member hold, and the actors who edit it.
type r5World struct {
	c                        *role.Role // the role being edited, level 30
	owner, admin, mgr        authority.Actor
	super, op                authority.Actor
	peerMgr, tlHolder, exec  authority.Member // holders of C (peerMgr holds Sales Manager too)
	inactiveAdmin            authority.Member // an inactive admin holding C
	inactiveExec             authority.Member // an inactive executive holding C
	inactivePeer             authority.Member // an inactive peer manager holding C
	ownerHolder, superHolder authority.Member
	mgrHolder                authority.Member // the acting manager's own membership, holding C
	ownerM                   authority.Member
}

func newR5World(t *testing.T) r5World {
	t.Helper()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Crm.Leads.Read)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false, p.Crm.Leads.Read)
	superR := mkRole(7, tA, "SuperAdmin", true, 0, true)
	c := mkRole(30, tA, "Shared custom", false, 30, false, p.Crm.Leads.Read)

	w := r5World{c: c}
	w.ownerM = mkMember(t, 11, tA, true, "", ownerR, c)
	mgrM := mkMember(t, 15, tA, true, "", mgrR)
	w.mgrHolder = mkMember(t, 15, tA, true, "", mgrR, c)
	w.peerMgr = mkMember(t, 16, tA, true, "", mgrR, c)
	w.tlHolder = mkMember(t, 17, tA, true, "", c)
	w.exec = mkMember(t, 18, tA, true, "", userR, c)
	w.inactiveAdmin = mkMember(t, 20, tA, false, "", adminR, c)
	w.inactiveExec = mkMember(t, 24, tA, false, "", userR, c)
	w.inactivePeer = mkMember(t, 25, tA, false, "", mgrR, c)
	w.ownerHolder = mkMember(t, 12, tA, true, "", ownerR, c)
	w.superHolder = mkMember(t, 23, tA, true, "", superR, c)

	w.owner = actorOf(t, mkMember(t, 11, tA, true, "", ownerR), authority.RankOwner, adminEffective()...)
	w.admin = actorOf(t, mkMember(t, 13, tA, true, "", adminR), authority.RankAdmin, adminEffective()...)
	w.mgr = actorOf(t, mgrM, authority.RankManager, p.Crm.Leads.Read, p.Roles.Update)
	w.super = mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	w.op = mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.RolesManage}})
	return w
}

func hs(ms ...authority.Member) authority.RoleHolders { return authority.RoleHolders{Holders: ms} }

// TestRoleEdits_ActOnEveryActiveHolder is the holders rule: every role decision
// that changes what a role confers (and a re-level, and a delete) is a decision
// to act on each active holder.
func TestRoleEdits_ActOnEveryActiveHolder(t *testing.T) {
	t.Parallel()
	w := newR5World(t)
	perm := permission.IdentityPermissions.Crm.Leads.Read // held by every actor that has to hold the name
	// each role decision, run with the same holders
	run := func(a authority.Actor, h authority.RoleHolders) map[string]error {
		return map[string]error{
			"grant":   a.MayGrantRolePermission(w.c, perm, h),
			"revoke":  a.MayRevokeRolePermission(w.c, perm, h),
			"replace": a.MayReplaceRolePermissions(w.c, nil, h),
			"delete":  a.MayDeactivateRole(w.c, h),
			"relevel": a.MayEditRole(w.c, 40, h),
		}
	}
	cases := []struct {
		name string
		a    authority.Actor
		h    authority.RoleHolders
		want error
	}{
		{"manager, a peer manager holds it", w.mgr, hs(w.peerMgr), authority.ErrInsufficientRank},
		{"manager, a junior executive holds it", w.mgr, hs(w.exec), nil},
		{"manager, a junior and a peer hold it (one bad holder refuses all)", w.mgr, hs(w.exec, w.peerMgr), authority.ErrInsufficientRank},
		{"manager, an active senior admin holds it", w.mgr, authority.RoleHolders{Holders: []authority.Member{mkMember(t, 21, tA, true, "", mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false), w.c)}}, authority.ErrInsufficientRank},
		// hierarchy round 6: an inactive holder counts (fail closed)
		{"manager, the only senior holder is inactive", w.mgr, hs(w.exec, w.inactiveAdmin), authority.ErrInsufficientRank},
		{"admin, an inactive junior holder", w.admin, hs(w.exec, w.inactiveExec), nil},
		{"manager, an inactive peer holder", w.mgr, hs(w.exec, w.inactivePeer), authority.ErrInsufficientRank},
		{"manager holds the role themself", w.mgr, hs(w.mgrHolder, w.exec), authority.ErrSelfTarget},
		// hierarchy round 6: owners are exempt from the self-holder refusal
		{"owner holds the role themself", w.owner, hs(w.ownerM, w.exec), nil},
		{"owner holds the role themself and another owner does too", w.owner, hs(w.ownerM, w.ownerHolder), nil},
		{"admin holds the role themself", w.admin, hs(mkMember(t, 13, tA, true, "", mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false), w.c)), authority.ErrSelfTarget},
		{"owner, another owner holds it", w.owner, hs(w.ownerHolder, w.exec), nil},
		{"admin, an owner holds it", w.admin, hs(w.ownerHolder), authority.ErrInsufficientRank},
		{"admin, a super-admin member holds it", w.admin, hs(w.superHolder), authority.ErrInsufficientRank},
		{"owner, a super-admin member holds it", w.owner, hs(w.superHolder), authority.ErrInsufficientRank},
		{"super user, any holders", w.super, hs(w.ownerHolder, w.peerMgr, w.superHolder, w.exec), nil},
		{"exempt operator elsewhere, any holders", w.op, hs(w.peerMgr, w.exec), nil},
		{"no holders at all", w.mgr, authority.RoleHolders{}, nil},
		{"a zero holder is no authority", w.mgr, hs(authority.Member{}), authority.ErrNoAuthority},
	}
	for _, c := range cases {
		for op, got := range run(c.a, c.h) {
			// only "who holds it" varies, so every decision gives the same verdict
			want := c.want
			if (want == nil) != (got == nil) || (want != nil && !errors.Is(got, want)) {
				t.Errorf("%s / %s: %v, want %v", c.name, op, got, want)
			}
		}
	}
}

// A rename needs no holders, and a re-level to the level the role already has
// changes no holder: neither consults them.
func TestRoleEdits_RenameAndNoOpReLevelIgnoreHolders(t *testing.T) {
	t.Parallel()
	w := newR5World(t)
	cases := []decision{
		{"rename only", w.mgr.MayEditRole(w.c, authority.NoLevelChange, hs(w.peerMgr)), nil},
		{"re-level to the current level", w.mgr.MayEditRole(w.c, 30, hs(w.peerMgr)), nil},
		{"a real re-level does", w.mgr.MayEditRole(w.c, 31, hs(w.peerMgr)), authority.ErrInsufficientRank},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
	if authority.ChangesLevel(w.c, authority.NoLevelChange) || authority.ChangesLevel(w.c, 30) || !authority.ChangesLevel(w.c, 31) || authority.ChangesLevel(nil, 31) {
		t.Error("ChangesLevel must be true only for a real move of a real role")
	}
}

// TestReLevel_KeepsReportingLinesStrictlyOrdered: the re-level reporting rule.
func TestReLevel_KeepsReportingLinesStrictlyOrdered(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	seniorR := mkRole(4, tA, "Senior", false, 15, false)
	execRole := mkRole(31, tA, "Exec2", false, 50, false) // the role being edited
	other := mkRole(32, tA, "Other", false, 25, false)    // another role a holder may hold
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	admin := actorOf(t, mkMember(t, 13, tA, true, "", adminR), authority.RankAdmin, adminEffective()...)
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})

	mgrM := mkMember(t, 40, tA, true, "", mgrR)
	seniorM := mkMember(t, 41, tA, true, "", seniorR)
	underMgr := mkMember(t, 42, tA, true, mgrM.ID(), execRole)           // holder reporting to a rank-20 manager
	underSenior := mkMember(t, 43, tA, true, seniorM.ID(), execRole)     // holder reporting to a rank-15 manager
	twoRoles := mkMember(t, 44, tA, true, mgrM.ID(), execRole, other)    // holder whose other role is rank 25
	leaver := mkMember(t, 45, tA, false, mgrM.ID(), execRole)            // a holder who has left, under the manager
	orphan := mkMember(t, 46, tA, true, memberid.ID(uid(999)), execRole) // manager never loaded
	boss := mkMember(t, 47, tA, true, "", execRole)                      // a holder with a direct report
	report := mkMember(t, 48, tA, true, boss.ID(), mkRole(33, tA, "Report", false, 60, false))
	bossAndReport := mkMember(t, 49, tA, true, boss.ID(), execRole) // both boss and report hold the role

	highR := mkRole(37, tA, "High", false, 15, false)
	brokenUnder := mkMember(t, 50, tA, true, mgrM.ID(), highR) // rank 15 under a rank-20 manager: broken already
	leftMgr := mkMember(t, 51, tA, false, "", mkRole(35, tA, "Gone manager", false, 40, false))
	underLeftMgr := mkMember(t, 52, tA, true, leftMgr.ID(), execRole)
	leftReport := mkMember(t, 53, tA, false, boss.ID(), mkRole(36, tA, "Gone report", false, 60, false))
	linked := func(ms ...authority.Member) []authority.Member { return ms }
	h := func(holders []authority.Member, link ...authority.Member) authority.RoleHolders {
		return authority.RoleHolders{Holders: holders, Linked: link}
	}
	cases := []decision{
		// the holder against their manager
		{"new level equal to the manager's rank breaks the line", admin.MayEditRole(execRole, 20, h(linked(underMgr), mgrM)), authority.ErrRoleLevelBreaksReporting},
		{"new level senior to the manager's rank breaks the line", admin.MayEditRole(execRole, 16, h(linked(underMgr), mgrM)), authority.ErrRoleLevelBreaksReporting},
		{"new level one below the manager's rank holds", admin.MayEditRole(execRole, 21, h(linked(underMgr), mgrM)), nil},
		{"a senior manager is not broken by the same move", admin.MayEditRole(execRole, 16, h(linked(underSenior), seniorM)), nil},
		{"the holder's other role keeps their rank (25 stays junior to 20)", admin.MayEditRole(execRole, 30, h(linked(twoRoles), mgrM)), nil},
		{"the holder's other role decides when it is more senior than the new level", admin.MayEditRole(execRole, 90, h(linked(twoRoles), mgrM)), nil},
		{"a holder who has left is not checked", admin.MayEditRole(execRole, 11, h(linked(leaver), mgrM)), nil},
		{"a manager that was not loaded fails closed", admin.MayEditRole(execRole, 90, h(linked(orphan))), authority.ErrNoAuthority},
		// the holder against their direct reports
		{"a holder moved to or below their report breaks the line (the report is at 60)", admin.MayEditRole(execRole, 60, h(linked(boss), report)), authority.ErrRoleLevelBreaksReporting},
		{"a holder moved just above their report holds", admin.MayEditRole(execRole, 59, h(linked(boss), report)), nil},
		// hierarchy round 6: only a NEWLY broken line blocks
		{"both ends hold the role: they were equal already, so nothing is newly broken", admin.MayEditRole(execRole, 40, h(linked(boss, bossAndReport))), nil},
		{"a line already broken and still broken does not block", admin.MayEditRole(highR, 18, h(linked(brokenUnder), mgrM)), nil},
		{"a re-level that improves a broken line is allowed", admin.MayEditRole(highR, 25, h(linked(brokenUnder), mgrM)), nil},
		{"a manager who has left is ignored", admin.MayEditRole(execRole, 40, h(linked(underLeftMgr), leftMgr)), nil},
		{"the same move against an active manager is refused", admin.MayEditRole(execRole, 20, h(linked(underMgr), mgrM)), authority.ErrRoleLevelBreaksReporting},
		{"a direct report who has left is ignored", admin.MayEditRole(execRole, 60, h(linked(boss), leftReport)), nil},
		// a re-level that moves nobody's rank
		{"a no-op re-level is not checked", admin.MayEditRole(execRole, 50, h(linked(underMgr), mgrM)), nil},
		{"the rule binds a super user too", super.MayEditRole(execRole, 20, h(linked(underMgr), mgrM)), authority.ErrRoleLevelBreaksReporting},
		{"no holders, nothing to break", admin.MayEditRole(execRole, 20, authority.RoleHolders{}), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestUnrevoke_NeedsTheAdminTier: removing a name from a member's revoked list
// needs rank <= Admin (or exemption), on top of the ceiling.
func TestUnrevoke_NeedsTheAdminTier(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x := p.Crm.Leads.Assign
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	target := mkMemberOv(t, 18, tA, nil, []string{x}, userR)
	targetOther := mkMemberOv(t, 19, tA, nil, []string{p.Crm.Leads.Read}, userR)

	aOwner := actorOf(t, mkMember(t, 11, tA, true, "", ownerR), authority.RankOwner, adminEffective()...)
	aAdmin := actorOf(t, mkMember(t, 13, tA, true, "", adminR), authority.RankAdmin, adminEffective()...)
	aMgr := actorOf(t, mkMember(t, 15, tA, true, "", mgrR), authority.RankManager, x, p.Crm.Leads.Read)
	aSenior := actorOf(t, mkMember(t, 16, tA, true, "", mkRole(8, tA, "Senior", false, 15, false)), authority.RankAdmin+5, x)
	aAdminNoName := actorOf(t, mkMember(t, 17, tA, true, "", adminR), authority.RankAdmin, p.Crm.Leads.Read)
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	op := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	imp := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(93)), TenantID: tA, Rank: rk(authority.RankOwner), IsImpersonation: true, EffectivePermissions: adminEffective()})

	lift := authority.Overrides{}
	keep := authority.Overrides{Revoked: []string{x}}
	addMore := authority.Overrides{Revoked: []string{x, p.Crm.Leads.Read}}
	cases := []decision{
		{"manager holding the name lifts the revoke", aMgr.MayChangeOverrides(target, lift), authority.ErrGrantExceedsAuthority},
		{"a rank-15 senior manager is still below the Admin tier", aSenior.MayChangeOverrides(target, lift), authority.ErrGrantExceedsAuthority},
		{"manager leaves the revoke in place", aMgr.MayChangeOverrides(target, keep), nil},
		{"manager adds a revoke without lifting one", aMgr.MayChangeOverrides(target, addMore), nil},
		{"manager lifts one revoke of two, keeping the other", aMgr.MayChangeOverrides(mkMemberOv(t, 20, tA, nil, []string{x, p.Crm.Leads.Read}, userR), authority.Overrides{Revoked: []string{p.Crm.Leads.Read}}), authority.ErrGrantExceedsAuthority},
		{"admin holding the name lifts it", aAdmin.MayChangeOverrides(target, lift), nil},
		{"admin not holding the name still hits the ceiling", aAdminNoName.MayChangeOverrides(target, lift), authority.ErrGrantExceedsAuthority},
		{"owner lifts it", aOwner.MayChangeOverrides(target, lift), nil},
		{"an impersonation session is Admin-equivalent", imp.MayChangeOverrides(target, lift), nil},
		{"super user lifts it", super.MayChangeOverrides(target, lift), nil},
		{"exempt operator lifts it", op.MayChangeOverrides(target, lift), nil},
		{"lifting a revoke the manager holds, on another name", aMgr.MayChangeOverrides(targetOther, lift), authority.ErrGrantExceedsAuthority},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestMayReactivate_OwnersFromOutsideNeedTheOwnershipPermission mirrors the
// deactivation gate.
func TestMayReactivate_OwnersFromOutsideNeedTheOwnershipPermission(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	owner2 := mkMember(t, 12, tA, false, "", ownerR)
	user := mkMember(t, 18, tA, false, "", userR)
	mk := func(perms ...string) authority.Actor {
		return mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: perms})
	}
	aOwner := actorOf(t, mkMember(t, 11, tA, true, "", ownerR), authority.RankOwner, adminEffective()...)
	aAdmin := actorOf(t, mkMember(t, 13, tA, true, "", adminR), authority.RankAdmin, adminEffective()...)
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	cases := []decision{
		{"operator with users.manage only, an owner", mk(p.Platform.UsersManage).MayReactivate(owner2), authority.ErrOwnershipAuthorityRequired},
		{"operator with roles.manage only, an owner", mk(p.Platform.RolesManage).MayReactivate(owner2), authority.ErrOwnershipAuthorityRequired},
		{"operator with the ownership permission, an owner", mk(p.Platform.UsersManage, p.Platform.TenantsOwnership).MayReactivate(owner2), nil},
		{"operator with users.manage only, a non-owner", mk(p.Platform.UsersManage).MayReactivate(user), nil},
		{"super user, an owner", super.MayReactivate(owner2), nil},
		{"an owner inside the tenant, an owner", aOwner.MayReactivate(owner2), nil},
		{"an admin inside the tenant, an owner (rank decides)", aAdmin.MayReactivate(owner2), authority.ErrInsufficientRank},
		{"an admin, a non-owner", aAdmin.MayReactivate(user), nil},
		{"zero actor", authority.Actor{}.MayReactivate(user), authority.ErrNoAuthority},
		{"zero member", aOwner.MayReactivate(authority.Member{}), authority.ErrNoAuthority},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestApprove_AdminMustHoldList pins both sides of every name an Admin-tier
// approver may approve only while holding it (hierarchy round 5 added the last
// nine); a day-to-day name stays approvable without holding it.
func TestApprove_AdminMustHoldList(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	requester := mkMember(t, 18, tA, true, "", userR)
	admin := mkMember(t, 13, tA, true, "", adminR)
	mustHold := []string{
		p.Roles.Assign, p.Roles.Revoke, p.Roles.Approve,
		p.Users.UpdatePermissions,
		p.Tenants.Update, p.Tenants.UpdateSettings, p.Marketplace.Leads.Purchase, p.Marketplace.Wallet.Read, p.Orders.Payments.Record,
		p.Meta.RequestPermissionElevation, p.Users.View, p.Roles.View, p.Tenants.View,
		p.Crm.Leads.ReadAll, p.Tasks.WorkItems.ReadAll, p.Orders.Payments.Read, p.Orders.Invoices.Read,
	}
	var cases []decision
	bare := actorOf(t, admin, authority.RankAdmin, p.Crm.Leads.Read)
	for _, name := range mustHold {
		holder := actorOf(t, admin, authority.RankAdmin, name)
		cases = append(cases,
			decision{"an admin who holds " + name, holder.MayApprove(requester, name), nil},
			decision{"an admin who does not hold " + name, bare.MayApprove(requester, name), authority.ErrGrantExceedsAuthority},
		)
	}
	// Hierarchy round 6 (the owner's ruling: Admin approves everything day-to-day): the
	// user-lifecycle names left the list, so HR approvals are not owner-only.
	for _, name := range []string{p.Crm.Leads.Assign, p.Tasks.WorkItems.Reassign, p.Inventory.Stock.Read,
		p.Users.Update, p.Users.Deactivate, p.Users.Reactivate, p.Users.Unlock} {
		cases = append(cases, decision{"an admin approves the day-to-day " + name + " without holding it", bare.MayApprove(requester, name), nil})
	}
	// Owner ruling 2026-11-21: users.create is admin-tier-only, so no approver confers it below the tier.
	cases = append(cases, decision{"an admin approves identity.users.create for a rank-50 requester", bare.MayApprove(requester, p.Users.Create), authority.ErrAdminTierOnly})
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestCapApprovalExpiry: an approval never outlives the approver's own grant.
func TestCapApprovalExpiry(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x := p.Tasks.WorkItems.Reassign
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Roles.Approve)
	mgrRoleHoldsX := mkRole(4, tA, "Mgr with X", false, 20, false, p.Roles.Approve, x)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	req := mkMember(t, 18, tA, true, "", userR)
	soon, later := t0.Add(24*time.Hour), t0.Add(90*24*time.Hour)
	timed := func(name string, at time.Time) membership.GrantedOverride {
		return membership.GrantedOverride{Permission: permission.FromConstant(name), ExpiresAt: at}
	}
	narrow := func(n int, rank authority.Rank, roles []*role.Role, granted []membership.GrantedOverride, viaRoles []string, effective ...string) authority.Actor {
		fresh := mkMemberOv(t, n, tA, granted, nil, roles...)
		token := mkActor(t, authority.ActorInput{MembershipID: fresh.ID(), TenantID: tA, Rank: rk(rank), EffectivePermissions: effective})
		a := token.NarrowedBy(fresh, effective, viaRoles)
		if !a.Valid() {
			t.Fatal("narrowed actor invalid")
		}
		return a
	}
	mgrTimed := narrow(15, authority.RankManager, []*role.Role{mgrR}, []membership.GrantedOverride{timed(x, soon)}, []string{p.Roles.Approve}, p.Roles.Approve, x)
	mgrRole := narrow(16, authority.RankManager, []*role.Role{mgrRoleHoldsX}, nil, []string{p.Roles.Approve, x}, p.Roles.Approve, x)
	mgrRoleAndTimed := narrow(20, authority.RankManager, []*role.Role{mgrRoleHoldsX}, []membership.GrantedOverride{timed(x, soon)}, []string{p.Roles.Approve, x}, p.Roles.Approve, x)
	mgrBoth := narrow(17, authority.RankManager, []*role.Role{mgrR}, []membership.GrantedOverride{timed(x, soon), {Permission: permission.FromConstant(x)}}, []string{p.Roles.Approve}, p.Roles.Approve, x)
	adminTimedMustHold := narrow(13, authority.RankAdmin, []*role.Role{adminR}, []membership.GrantedOverride{timed(p.Users.UpdatePermissions, soon)}, nil, p.Users.UpdatePermissions)
	adminTimedDayToDay := narrow(14, authority.RankAdmin, []*role.Role{adminR}, []membership.GrantedOverride{timed(x, soon)}, nil, x)
	mgrTimedAdminKey := narrow(19, authority.RankManager, []*role.Role{mgrR}, []membership.GrantedOverride{timed(p.Meta.TenantAdmin, soon)}, []string{p.Roles.Approve}, p.Roles.Approve, p.Meta.TenantAdmin, x)
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	reqB := mkMember(t, 28, tB, true, "", mkRole(25, tB, role.SystemRoles.Tenant.SalesExecutive, false, 50, false))

	cases := []struct {
		name string
		got  time.Time
		want time.Time
	}{
		{"manager holding X only through a timed override is capped", mgrTimed.CapApprovalExpiry(req, x, later), soon},
		{"an approval shorter than the approver's grant is untouched", mgrTimed.CapApprovalExpiry(req, x, soon.Add(-time.Hour)), soon.Add(-time.Hour)},
		{"manager holding X through a role is not capped", mgrRole.CapApprovalExpiry(req, x, later), later},
		{"manager holding X through a role AND a timed override is not capped", mgrRoleAndTimed.CapApprovalExpiry(req, x, later), later},
		{"manager with a permanent grant besides the timed one is not capped", mgrBoth.CapApprovalExpiry(req, x, later), later},
		{"admin approving a must-hold name held only by a timed grant is capped", adminTimedMustHold.CapApprovalExpiry(req, p.Users.UpdatePermissions, later), soon},
		{"admin approving a day-to-day name needs no holding, so no cap", adminTimedDayToDay.CapApprovalExpiry(req, x, later), later},
		{"a timed tenant.admin grant caps every name it implies", mgrTimedAdminKey.CapApprovalExpiry(req, x, later), soon},
		{"super user is never capped", super.CapApprovalExpiry(reqB, x, later), later},
		{"zero actor returns the wanted time", authority.Actor{}.CapApprovalExpiry(req, x, later), later},
	}
	for _, c := range cases {
		if !c.got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", c.name, c.got, c.want)
		}
	}
}

func TestMayDecideAny(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	owner := actorOf(t, mkMember(t, 11, tA, true, "", ownerR), authority.RankOwner, adminEffective()...)
	admin := actorOf(t, mkMember(t, 13, tA, true, "", mkRole(2, tA, "Administrator", false, 10, false)), authority.RankAdmin)
	mgrApprover := actorOf(t, mkMember(t, 15, tA, true, "", mgrR), authority.RankManager, p.Roles.Approve)
	mgrPlain := actorOf(t, mkMember(t, 16, tA, true, "", mgrR), authority.RankManager, p.Crm.Leads.Read)
	user := actorOf(t, mkMember(t, 18, tA, true, "", userR), authority.RankUser, p.Crm.Leads.Read)
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	op := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	imp := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(93)), TenantID: tA, Rank: rk(authority.RankOwner), IsImpersonation: true, EffectivePermissions: adminEffective()})
	for name, c := range map[string]struct {
		a    authority.Actor
		in   tenancy.ID
		want bool
	}{
		"owner":                                {owner, tA, true},
		"admin without any approve permission": {admin, tA, true},
		"manager with roles.approve":           {mgrApprover, tA, true},
		"manager without roles.approve":        {mgrPlain, tA, false},
		"user without roles.approve":           {user, tA, false},
		"owner asked about another tenant":     {owner, tB, false},
		"super user anywhere":                  {super, tB, true},
		"exempt operator in another tenant":    {op, tA, true},
		"impersonation session":                {imp, tA, false},
		"zero actor":                           {authority.Actor{}, tA, false},
	} {
		if got := c.a.MayDecideAny(c.in); got != c.want {
			t.Errorf("%s: MayDecideAny = %v, want %v", name, got, c.want)
		}
	}
}

// A company member never holds the platform-managed role names: neither listed nor implied by
// tenant.admin, whatever the claim carries. Platform authority does.
func TestEffectiveSet_PlatformManagedRoleNamesNeedThePlatformFact(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	const tenant tenancy.ID = "0190a000-0000-7000-8000-00000000000a"
	in := authority.ActorInput{MembershipID: memberid.ID("0190a000-0000-7000-8000-000000000001"), TenantID: tenant,
		EffectivePermissions: []string{p.Meta.TenantAdmin, p.Roles.Create}}
	for _, manage := range []bool{false, true} {
		in.MayManageRoles = manage
		a, err := authority.NewActor(in)
		if err != nil {
			t.Fatalf("NewActor: %v", err)
		}
		for _, n := range []string{p.Roles.Create, p.Roles.Update, p.Roles.Manage} {
			if got := a.Holds(n, tenant); got != manage {
				t.Errorf("manage=%v: holds(%s) = %v", manage, n, got)
			}
		}
		if !a.Holds(p.Roles.Assign, tenant) {
			t.Errorf("manage=%v: tenant.admin must still imply identity.roles.assign", manage)
		}
	}
}
