package authority_test

import (
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	tA = tenancy.ID("0190a000-0000-7000-8000-00000000000a")
	tB = tenancy.ID("0190a000-0000-7000-8000-00000000000b")
	tP = tenancy.ID("0190a000-0000-7000-8000-00000000000f")
)

var t0 = time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)

func uid(n int) string { return fmt.Sprintf("0190a000-0000-7000-8000-%012d", n) }

func mkRole(n int, tid tenancy.ID, name string, sys bool, level int, super bool, perms ...string) *role.Role {
	ps := make([]*permission.Permission, 0, len(perms))
	for _, p := range perms {
		ps = append(ps, permission.FromConstant(p))
	}
	return role.UnmarshalFromDB(role.Snapshot{ID: role.ID(uid(n)), TenantID: tid, Name: name,
		IsSystemDefault: sys, IsSuperAdmin: super, HierarchyLevel: level, Permissions: ps, CreatedAt: t0, IsActive: true})
}

// mkMember builds a member of an active person: active true is an Active membership, false one
// whose member has left (ADR 0079; a switched-off member is built with mkMemberIn).
func mkMember(t *testing.T, n int, tid tenancy.ID, active bool, reportsTo memberid.ID, roles ...*role.Role) authority.Member {
	ids := make([]role.ID, 0, len(roles))
	for _, r := range roles {
		ids = append(ids, r.ID())
	}
	t.Helper()
	status := membership.StatusActive
	if !active {
		status = membership.StatusLeft
	}
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(n)), PersonID: person.ID(uid(n + 500)),
		TenantID: tid, Status: status, JoinedAt: t0, RoleAssignments: ids, ReportsTo: reportsTo})
	out, err := authority.MemberOf(m, roles, t0, activePerson())
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	return out
}

// rk is the *int the optional rank claim takes.
func rk(r authority.Rank) *int { n := int(r); return &n }

func adminEffective() []string {
	out := []string{permission.IdentityPermissions.Meta.TenantAdmin}
	for _, p := range permission.All() {
		if permission.ImpliedByTenantAdmin(p.Name()) {
			out = append(out, p.Name())
		}
	}
	return out
}

func mkActor(t *testing.T, in authority.ActorInput) authority.Actor {
	t.Helper()
	// The decision corpus predates the platform-authority fact: these actors act as platform
	// authority unless a test builds its own with NewActor (see role_platform_authority_test.go).
	in.MayManageRoles = true
	a, err := authority.NewActor(in)
	if err != nil {
		t.Fatalf("NewActor: %v", err)
	}
	return a
}

func TestPolicy_DecisionTable(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Roles.Approve)
	tlR := mkRole(4, tA, role.SystemRoles.Tenant.TeamLead, false, 30, false, p.Crm.Leads.Read, p.Roles.Approve)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false, p.Crm.Leads.Read)
	assignR := mkRole(6, tA, "Lead Router", false, 40, false, p.Crm.Leads.Assign)
	superR := mkRole(7, tA, "SuperAdmin", true, 0, true)

	owner1 := mkMember(t, 11, tA, true, "", ownerR)
	owner2 := mkMember(t, 12, tA, true, "", ownerR)
	admin := mkMember(t, 13, tA, true, "", adminR)
	admin2 := mkMember(t, 14, tA, true, "", adminR)
	mgr := mkMember(t, 15, tA, true, "", mgrR)
	mgr2 := mkMember(t, 16, tA, true, "", mgrR)
	tl := mkMember(t, 17, tA, true, mgr.ID(), tlR)
	user := mkMember(t, 18, tA, true, tl.ID(), userR)
	puppet := mkMember(t, 19, tA, true, mgr.ID())
	staleAdmin := mkMember(t, 20, tA, true, mgr.ID(), adminR) // upward link left over from an old rank
	leftMgr := mkMember(t, 21, tA, false, "", mgrR)
	userRB := mkRole(25, tB, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	foreign := mkMember(t, 22, tB, true, "", userRB)
	superMember := mkMember(t, 23, tA, true, "", superR)

	aOwner := mkActor(t, authority.ActorInput{MembershipID: owner1.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})
	aAdmin := mkActor(t, authority.ActorInput{MembershipID: admin.ID(), TenantID: tA, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	aMgr := mkActor(t, authority.ActorInput{MembershipID: mgr.ID(), TenantID: tA, Rank: rk(authority.RankManager), EffectivePermissions: []string{p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Roles.Approve}})
	aMgrNoApprove := mkActor(t, authority.ActorInput{MembershipID: mgr.ID(), TenantID: tA, Rank: rk(authority.RankManager), EffectivePermissions: []string{p.Crm.Leads.Read, p.Crm.Leads.ReadAll}})
	aTL := mkActor(t, authority.ActorInput{MembershipID: tl.ID(), TenantID: tA, Rank: rk(authority.RankTeamLead), EffectivePermissions: []string{p.Crm.Leads.Read, p.Roles.Approve}})
	aUser := mkActor(t, authority.ActorInput{MembershipID: user.ID(), TenantID: tA, Rank: rk(authority.RankUser), EffectivePermissions: []string{p.Crm.Leads.Read}})
	aSuper := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, Rank: rk(authority.RankOwner), IsSuperUser: true})
	aOp := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	aOpNoManage := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(92)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.TenantsView}})
	aImp := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(93)), TenantID: tA, Rank: rk(authority.RankOwner), IsImpersonation: true, EffectivePermissions: adminEffective()})
	var zero authority.Actor

	cases := []struct {
		name string
		got  error
		want error
	}{
		// H2 — act only downward
		{"zero actor", zero.MayActOn(user), authority.ErrNoAuthority},
		{"owner on owner", aOwner.MayActOn(owner2), nil},
		{"owner on admin", aOwner.MayActOn(admin), nil},
		{"admin on owner", aAdmin.MayActOn(owner1), authority.ErrInsufficientRank},
		{"admin on admin (lateral)", aAdmin.MayActOn(admin2), authority.ErrInsufficientRank},
		{"admin on manager", aAdmin.MayActOn(mgr), nil},
		{"team lead on user", aTL.MayActOn(user), nil},
		{"user on team lead (upward)", aUser.MayActOn(tl), authority.ErrInsufficientRank},
		{"self", aAdmin.MayActOn(admin), authority.ErrSelfTarget},
		{"cross tenant", aAdmin.MayActOn(foreign), authority.ErrNoAuthority},
		{"super-admin target", aOwner.MayActOn(superMember), authority.ErrInsufficientRank},
		{"super on super-admin", aSuper.MayActOn(superMember), nil},
		{"exempt operator on owner", aOp.MayActOn(owner1), nil},
		{"operator without manage", aOpNoManage.MayActOn(user), authority.ErrNoAuthority},
		{"impersonation on owner", aImp.MayActOn(owner1), authority.ErrInsufficientRank},
		{"impersonation on manager", aImp.MayActOn(mgr), nil},
		// H3 — grant ceiling
		{"owner confers tenant.admin", aOwner.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Meta.TenantAdmin)}), nil},
		{"admin confers tenant.admin", aAdmin.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Meta.TenantAdmin)}), authority.ErrGrantExceedsAuthority},
		{"admin confers read_all", aAdmin.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Crm.Leads.ReadAll)}), nil},
		{"manager confers unheld", aMgr.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Crm.Leads.Assign)}), authority.ErrGrantExceedsAuthority},
		{"manager confers held", aMgr.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Crm.Leads.ReadAll)}), nil},
		{"owner confers reserved", aOwner.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Platform.TenantsManage)}), authority.ErrGrantExceedsAuthority},
		{"super confers reserved", aSuper.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Platform.TenantsManage)}), nil},
		{"operator confers tenant.admin", aOp.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Meta.TenantAdmin)}), authority.ErrOwnershipAuthorityRequired},
		{"operator confers tenant suspend", aOp.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Tenants.Suspend)}), authority.ErrGrantExceedsAuthority},
		{"impersonation confers tenant.admin", aImp.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Meta.TenantAdmin)}), authority.ErrGrantExceedsAuthority},
		{"impersonation confers crm", aImp.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Crm.Leads.Read)}), nil},
		{"zero confers", zero.MayChangeOverrides(user, authority.Overrides{}), authority.ErrNoAuthority},
		// H3 — roles
		{"owner assigns owner role", aOwner.MayAssignRole(admin, ownerR), nil},
		{"admin assigns admin role", aAdmin.MayAssignRole(mgr, adminR), authority.ErrInsufficientRank},
		{"admin assigns manager role", aAdmin.MayAssignRole(user, mgrR), nil},
		{"manager assigns team lead role", aMgr.MayAssignRole(user, tlR), nil},
		{"manager assigns manager role", aMgr.MayAssignRole(user, mgrR), authority.ErrInsufficientRank},
		{"manager assigns role with unheld perm", aMgr.MayAssignRole(user, assignR), authority.ErrGrantExceedsAuthority},
		{"admin assigns super role", aAdmin.MayAssignRole(user, superR), authority.ErrGrantExceedsAuthority},
		{"impersonation assigns owner role", aImp.MayAssignRole(mgr, ownerR), authority.ErrInsufficientRank},
		{"operator assigns owner role", aOp.MayAssignRole(user, ownerR), authority.ErrOwnershipAuthorityRequired},
		{"admin revokes admin role from admin", aAdmin.MayRevokeRole(admin2, adminR, nil), authority.ErrInsufficientRank},
		{"admin creates level 11", aAdmin.MayCreateRole(tA, 11, nil, nil), nil},
		{"admin creates level 10", aAdmin.MayCreateRole(tA, 10, nil, nil), authority.ErrInsufficientRank},
		{"manager creates level 20", aMgr.MayCreateRole(tA, 20, nil, nil), authority.ErrInsufficientRank},
		{"admin relevels manager role to 15", aAdmin.MayEditRole(mgrR, 15, authority.RoleHolders{}), nil},
		{"admin relevels manager role to 5", aAdmin.MayEditRole(mgrR, 5, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"admin edits admin role", aAdmin.MayEditRole(adminR, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"owner edits owner role (system-default, immutable)", aOwner.MayEditRole(ownerR, authority.NoLevelChange, authority.RoleHolders{}), role.ErrSystemDefault},
		{"manager adds held perm to TL role", aMgr.MayGrantRolePermission(tlR, p.Crm.Leads.ReadAll, authority.RoleHolders{}), nil},
		{"manager adds unheld perm to TL role", aMgr.MayGrantRolePermission(tlR, p.Crm.Leads.Assign, authority.RoleHolders{}), authority.ErrGrantExceedsAuthority},
		{"admin adds tenant.admin to TL role", aAdmin.MayGrantRolePermission(tlR, p.Meta.TenantAdmin, authority.RoleHolders{}), authority.ErrGrantExceedsAuthority},
		{"parent more senior", aAdmin.MaySetRoleParent(tlR, mgrR), nil},
		{"parent not more senior", aAdmin.MaySetRoleParent(mgrR, tlR), authority.ErrRoleParentNotEligible},
		{"clear parent", aAdmin.MaySetRoleParent(tlR, nil), nil},
		{"junior edits parent", aTL.MaySetRoleParent(mgrR, adminR), authority.ErrInsufficientRank},
		// H4 — managers
		{"admin links user to manager", aAdmin.MayReplaceManager(user, mgr, &tl), nil},
		{"upward link", aAdmin.MayReplaceManager(mgr, user, nil), authority.ErrManagerNotEligible},
		{"lateral link", aAdmin.MayReplaceManager(mgr, mgr2, nil), authority.ErrManagerNotEligible},
		{"manager who has left", aAdmin.MayReplaceManager(user, leftMgr, &tl), authority.ErrManagerNotEligible},
		{"manager appoints self", aMgr.MayReplaceManager(puppet, mgr, &mgr), nil},
		{"team lead appoints senior", aTL.MayReplaceManager(user, mgr, &tl), authority.ErrInsufficientRank},
		{"admin unlinks from manager", aAdmin.MayClearManager(tl, &mgr), nil},
		{"team lead unlinks own report", aTL.MayClearManager(user, &tl), nil},
		{"team lead unlinks senior's report", aTL.MayClearManager(puppet, &mgr), authority.ErrInsufficientRank},
		// H4 — approvals
		{"manager approves report held perm", aMgr.MayApprove(tl, p.Crm.Leads.ReadAll), nil},
		{"manager approves unheld perm", aMgr.MayApprove(tl, p.Crm.Leads.Assign), authority.ErrGrantExceedsAuthority},
		{"manager approves puppet", aMgr.MayApprove(puppet, p.Crm.Leads.Read), nil},
		{"manager without roles.approve", aMgrNoApprove.MayApprove(tl, p.Crm.Leads.Read), authority.ErrNotApprover},
		{"manager not the requester's manager", aMgr.MayApprove(user, p.Crm.Leads.Read), authority.ErrNotApprover},
		{"stale upward link", aMgr.MayApprove(staleAdmin, p.Crm.Leads.Read), authority.ErrInsufficientRank},
		{"admin approves anyone below", aAdmin.MayApprove(user, p.Crm.Leads.Assign), nil},
		{"admin approves owner", aAdmin.MayApprove(owner1, p.Crm.Leads.Read), authority.ErrInsufficientRank},
		{"tenant.admin not requestable", aOwner.MayApprove(user, p.Meta.TenantAdmin), authority.ErrGrantExceedsAuthority},
		{"self approval", aUser.MayApprove(user, p.Crm.Leads.Read), authority.ErrSelfTarget},
		{"impersonation approves", aImp.MayApprove(user, p.Crm.Leads.Read), authority.ErrImpersonationNotAllowed},
		{"operator approves", aOp.MayApprove(user, p.Crm.Leads.Assign), nil},
		{"manager denies report", aMgr.MayDeny(tl), nil},
		{"manager denies non-report", aMgr.MayDeny(user), authority.ErrNotApprover},
		{"admin denies", aAdmin.MayDeny(user), nil},
		// H6 — guards
		{"last owner", authority.GuardLastOwner(owner1, []authority.Member{owner1}), authority.ErrLastOwnerProtected},
		{"second owner remains", authority.GuardLastOwner(owner1, []authority.Member{owner1, owner2}), nil},
		{"non-owner target", authority.GuardLastOwner(admin, []authority.Member{owner1}), nil},
		{"owner keeps tenant.admin", aOwner.MayChangeOverrides(owner2, authority.Overrides{Granted: grants(p.Meta.TenantAdmin), Revoked: []string{p.Meta.TenantAdmin}}), authority.ErrOwnerProtected},
		{"owner other revoke ok", aOwner.MayChangeOverrides(owner2, authority.Overrides{Granted: grants(p.Crm.Leads.Read), Revoked: []string{p.Crm.Leads.Read}}), nil},
		{"admin may lose tenant.admin override", aOwner.MayChangeOverrides(admin, authority.Overrides{Granted: grants(p.Meta.TenantAdmin), Revoked: []string{p.Meta.TenantAdmin}}), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.want == nil && tc.got != nil {
				t.Fatalf("got %v, want nil", tc.got)
			}
			if tc.want != nil && !errors.Is(tc.got, tc.want) {
				t.Fatalf("got %v, want %v", tc.got, tc.want)
			}
		})
	}
}

func TestRank_TierClampAndRankOf(t *testing.T) {
	t.Parallel()
	for lvl, want := range map[int]authority.Tier{0: authority.TierOwner, 5: authority.TierAdmin, 10: authority.TierAdmin,
		15: authority.TierManager, 20: authority.TierManager, 25: authority.TierTeamLead, 30: authority.TierTeamLead, 50: authority.TierUser, 99: authority.TierUser} {
		if got := authority.Rank(lvl).Tier(); got != want {
			t.Errorf("Rank(%d).Tier() = %s, want %s", lvl, got, want)
		}
	}
	if authority.ClampRank(-1) != authority.RankNone || authority.ClampRank(150) != authority.RankNone || authority.ClampRank(20) != authority.RankManager {
		t.Fatal("ClampRank must fail closed outside [0,99]")
	}
	deleted := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(uid(1)), TenantID: tA, Name: "Gone", HierarchyLevel: 1})
	if got := authority.RankOf([]*role.Role{mkRole(2, tA, "M", false, 20, false), mkRole(3, tA, "U", false, 50, false), deleted}); got != authority.RankManager {
		t.Fatalf("RankOf = %d, want 20 (deleted roles ignored)", got)
	}
	if authority.RankOf(nil) != authority.RankNone {
		t.Fatal("no roles → RankNone")
	}
}

func TestNewActor_ValidationAndImpersonationRank(t *testing.T) {
	t.Parallel()
	if _, err := authority.NewActor(authority.ActorInput{TenantID: tA}); !errors.Is(err, authority.ErrNoAuthority) {
		t.Fatalf("missing membership: %v", err)
	}
	if _, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(uid(1)), TenantID: tA, IsImpersonation: true, IsPlatformOperator: true}); !errors.Is(err, authority.ErrNoAuthority) {
		t.Fatalf("impersonating operator: %v", err)
	}
	imp := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(1)), TenantID: tA, Rank: rk(authority.RankOwner), IsImpersonation: true,
		EffectivePermissions: []string{"not.a.permission", permission.IdentityPermissions.Crm.Leads.Read}})
	target := mkMember(t, 18, tA, true, "", mkRole(5, tA, "Exec", false, 50, false))
	if imp.Rank() != authority.RankAdmin {
		t.Fatalf("impersonation rank = %d, want Admin", imp.Rank())
	}
	if imp.MayChangeOverrides(target, authority.Overrides{Granted: grants("not.a.permission")}) == nil || imp.MayChangeOverrides(target, authority.Overrides{Granted: grants(permission.IdentityPermissions.Crm.Leads.Read)}) != nil {
		t.Fatal("unknown names dropped, known kept")
	}
	var zero authority.Actor
	if zero.Valid() || zero.Rank() != authority.RankNone {
		t.Fatal("zero Actor must hold nothing and rank RankNone")
	}
}

func TestDelta(t *testing.T) {
	t.Parallel()
	got := authority.Delta([]string{"a", "b", "b"}, []string{"b", "c"})
	if fmt.Sprint(got) != "[a c]" {
		t.Fatalf("Delta = %v, want [a c]", got)
	}
}

// grants builds permanent grant entries.
func grants(names ...string) []authority.Override {
	out := make([]authority.Override, 0, len(names))
	for _, n := range names {
		out = append(out, authority.Override{Name: n})
	}
	return out
}

func activePerson() authority.PersonState {
	return authority.NewPersonState(true, false)
}

func suspendedPerson() authority.PersonState {
	return authority.NewPersonState(true, true)
}

// mkMemberOv builds an active member who already holds the given overrides
// (granted with their expiry, revoked by name).
func mkMemberOv(t *testing.T, n int, tid tenancy.ID, granted []membership.GrantedOverride, revoked []string, roles ...*role.Role) authority.Member {
	t.Helper()
	rids := make([]role.ID, 0, len(roles))
	for _, r := range roles {
		rids = append(rids, r.ID())
	}
	rev := make([]*permission.Permission, 0, len(revoked))
	for _, name := range revoked {
		rev = append(rev, permission.FromConstant(name))
	}
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(n)), PersonID: person.ID(uid(n + 500)),
		TenantID: tid, Status: membership.StatusActive, JoinedAt: t0, RoleAssignments: rids,
		GrantedPermissions: granted, RevokedPermissions: rev})
	out, err := authority.MemberOf(m, roles, t0, activePerson())
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	return out
}

// permanent is a never-expiring grant of name.
func permanent(name string) membership.GrantedOverride {
	return membership.GrantedOverride{Permission: permission.FromConstant(name)}
}

// boundary pins every comparison, tenant check and exemption branch of the
// policy: each case below fails if the corresponding line is flipped or deleted.
func TestPolicy_Boundaries(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ta := p.Meta.TenantAdmin

	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, ta)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, ta)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Crm.Leads.Read, p.Roles.Approve)
	mgrR2 := mkRole(4, tA, "Purchase Manager", false, 20, false, p.Roles.Approve)
	seniorMgrR := mkRole(5, tA, "Senior Manager", false, 15, false, p.Roles.Approve)
	tlR := mkRole(6, tA, role.SystemRoles.Tenant.TeamLead, false, 30, false, p.Crm.Leads.Read, p.Roles.Approve)
	userR := mkRole(7, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	lvl11TA := mkRole(8, tA, "Almost Manager", false, 11, false, ta)
	superR := mkRole(9, tA, "SuperAdmin", true, 0, true)
	foreignRole := mkRole(10, tB, "Foreign Manager", false, 20, false)
	foreignUserR := mkRole(11, tB, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	foreignMgrR := mkRole(12, tB, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	platformUserR := mkRole(13, tP, "Platform Exec", false, 50, false)
	customSuperR := mkRole(14, tA, "Custom Super", false, 20, true) // a super-admin role that is not system-default

	owner := mkMember(t, 21, tA, true, "", ownerR)
	admin := mkMember(t, 22, tA, true, "", adminR)
	admin2 := mkMember(t, 23, tA, true, "", adminR)
	mgr := mkMember(t, 24, tA, true, "", mgrR)
	tl := mkMember(t, 25, tA, true, mgr.ID(), tlR)
	unmanaged := mkMember(t, 26, tA, true, "", userR)
	reportsToMgr := mkMember(t, 27, tA, true, mgr.ID(), userR)
	reportsToOwner := mkMember(t, 28, tA, true, owner.ID(), userR)
	reportsToAdmin2 := mkMember(t, 29, tA, true, admin2.ID(), userR)
	foreignMgr := mkMember(t, 30, tB, true, "", foreignMgrR)
	foreignUser := mkMember(t, 31, tB, true, "", foreignUserR)
	crossLinked := mkMember(t, 32, tA, true, foreignMgr.ID(), userR) // corrupt data: manager from another tenant
	platformUser := mkMember(t, 33, tP, true, "", platformUserR)
	staleSelf := mkMember(t, 34, tA, true, "", seniorMgrR) // fresh rank 15
	reportsToStaleSelf := mkMember(t, 35, tA, true, staleSelf.ID(), userR)
	superSelf := mkMember(t, 90, tP, true, "")
	opSelf := mkMember(t, 91, tP, true, "")

	act := func(id memberid.ID, tid tenancy.ID, rank *int, perms []string, mut func(*authority.ActorInput)) authority.Actor {
		in := authority.ActorInput{MembershipID: id, TenantID: tid, Rank: rank, EffectivePermissions: perms}
		if mut != nil {
			mut(&in)
		}
		return mkActor(t, in)
	}
	aOwner := act(owner.ID(), tA, rk(authority.RankOwner), adminEffective(), nil)
	aAdmin := act(admin.ID(), tA, rk(authority.RankAdmin), adminEffective(), nil)
	aTL := act(tl.ID(), tA, rk(authority.RankTeamLead), []string{p.Roles.Approve, p.Crm.Leads.Read}, nil)
	aSuper := act(superSelf.ID(), tP, nil, nil, func(in *authority.ActorInput) { in.IsSuperUser = true })
	aOp := act(opSelf.ID(), tP, rk(authority.RankNone), []string{p.Platform.UsersManage, p.Platform.RolesManage}, func(in *authority.ActorInput) { in.IsPlatformOperator = true })
	aOpRolesOnly := act(opSelf.ID(), tP, rk(authority.RankNone), []string{p.Platform.RolesManage}, func(in *authority.ActorInput) { in.IsPlatformOperator = true })
	aOpUsersOnly := act(opSelf.ID(), tP, rk(authority.RankNone), []string{p.Platform.UsersManage}, func(in *authority.ActorInput) { in.IsPlatformOperator = true })
	aNotOperator := act(opSelf.ID(), tP, rk(authority.RankNone), []string{p.Platform.UsersManage, p.Platform.RolesManage}, nil)
	aImp := act(memberid.ID(uid(93)), tA, rk(authority.RankOwner), adminEffective(), func(in *authority.ActorInput) { in.IsImpersonation = true })
	aOwnerNoAdminPerm := act(owner.ID(), tA, rk(authority.RankOwner), []string{p.Crm.Leads.Read}, nil)
	aHoldsReserved := act(admin.ID(), tA, rk(authority.RankAdmin), append(adminEffective(), p.Platform.TenantsManage), nil)
	aStaleSelf := act(staleSelf.ID(), tA, rk(authority.RankTeamLead), []string{p.Roles.Approve}, nil) // rank claim older than the roles

	cases := []decision{
		// strict comparisons
		{"re-level to exactly the actor's rank", aAdmin.MayEditRole(mgrR, 10, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"re-level to one below the actor's rank", aAdmin.MayEditRole(mgrR, 11, authority.RoleHolders{}), nil},
		{"edit a role at exactly the actor's rank", aAdmin.MayEditRole(mkRole(40, tA, "Peer Admin", false, 10, false), authority.NoLevelChange, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"edit a role one below the actor's rank", aAdmin.MayEditRole(mkRole(41, tA, "Junior Admin", false, 11, false), authority.NoLevelChange, authority.RoleHolders{}), nil},
		{"create a role at exactly the actor's rank", aAdmin.MayCreateRole(tA, 10, nil, nil), authority.ErrInsufficientRank},
		{"create a role one below the actor's rank", aAdmin.MayCreateRole(tA, 11, nil, nil), nil},
		{"assign a role at exactly the actor's rank", aTL.MayAssignRole(unmanaged, mkRole(42, tA, "Peer TL", false, 30, false)), authority.ErrInsufficientRank},
		{"assign a role one below the actor's rank", aTL.MayAssignRole(unmanaged, mkRole(43, tA, "Junior TL", false, 31, false)), nil},
		{"admin approves a peer admin", aAdmin.MayApprove(admin2, p.Crm.Leads.Read), authority.ErrInsufficientRank},
		{"admin approves a member one rank below", aAdmin.MayApprove(mkMember(t, 44, tA, true, "", lvl11TA), p.Crm.Leads.Read), nil},
		{"admin acts on a peer admin", aAdmin.MayActOn(admin2), authority.ErrInsufficientRank},
		{"parent at the same level", aAdmin.MaySetRoleParent(mgrR, mgrR2), authority.ErrRoleParentNotEligible},
		{"parent one level above", aAdmin.MaySetRoleParent(mgrR, seniorMgrR), nil},
		{"parent in another tenant", aAdmin.MaySetRoleParent(tlR, foreignRole), authority.ErrNoAuthority},
		{"admin appoints a peer admin as manager", aAdmin.MayReplaceManager(unmanaged, admin2, nil), nil},
		{"manager at the subordinate's rank", aAdmin.MayReplaceManager(unmanaged, mkMember(t, 45, tA, true, "", userR), nil), authority.ErrManagerNotEligible},
		{"unlink an equal-rank manager that is not the actor", aAdmin.MayClearManager(reportsToAdmin2, &admin2), authority.ErrInsufficientRank},
		{"unlink a more senior manager", aTL.MayClearManager(reportsToOwner, &owner), authority.ErrInsufficientRank},
		{"replacing a senior manager with oneself still needs the unlink right", aTL.MayReplaceManager(reportsToOwner, tl, &owner), authority.ErrInsufficientRank},
		// level range
		{"create at level 99", aAdmin.MayCreateRole(tA, 99, nil, nil), nil},
		{"create at level 100", aAdmin.MayCreateRole(tA, 100, nil, nil), authority.ErrInsufficientRank},
		{"create at level -1", aAdmin.MayCreateRole(tA, -1, nil, nil), authority.ErrInsufficientRank},
		{"super creates at level 0 (level 0 is only ever seeded)", aSuper.MayCreateRole(tA, 0, nil, nil), authority.ErrInsufficientRank},
		{"re-level to 150", aAdmin.MayEditRole(mgrR, 150, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"re-level to -5", aAdmin.MayEditRole(mgrR, -5, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"super re-levels to 150", aSuper.MayEditRole(mgrR, 150, authority.RoleHolders{}), authority.ErrInsufficientRank},
		// tenant checks
		{"approve a requester of another tenant", aAdmin.MayApprove(foreignUser, p.Crm.Leads.Read), authority.ErrNoAuthority},
		{"deny a requester of another tenant", aAdmin.MayDeny(foreignUser), authority.ErrNoAuthority},
		{"clear a manager that belongs to another tenant", aAdmin.MayClearManager(crossLinked, &foreignMgr), authority.ErrNoAuthority},
		{"edit another tenant's role", aAdmin.MayEditRole(foreignRole, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrNoAuthority},
		{"assign another tenant's role", aAdmin.MayAssignRole(unmanaged, foreignRole), authority.ErrNoAuthority},
		{"a super user assigns another tenant's role", aSuper.MayAssignRole(unmanaged, foreignRole), authority.ErrNoAuthority},
		{"a super user edits another tenant's role", aSuper.MayEditRole(foreignRole, authority.NoLevelChange, authority.RoleHolders{}), nil},
		{"create a role in another tenant", aAdmin.MayCreateRole(tB, 50, nil, nil), authority.ErrNoAuthority},
		{"act on another tenant's member", aAdmin.MayActOn(foreignUser), authority.ErrNoAuthority},
		// exempt branches
		{"super creates a role in another tenant", aSuper.MayCreateRole(tB, 11, nil, nil), nil},
		{"operator creates a role in another tenant", aOp.MayCreateRole(tB, 11, nil, nil), nil},
		{"operator edits another tenant's senior role", aOp.MayGrantRolePermission(adminR, p.Crm.Leads.Read, authority.RoleHolders{}), nil},
		{"super edits another tenant's senior role", aSuper.MayGrantRolePermission(adminR, p.Crm.Leads.Read, authority.RoleHolders{}), nil},
		{"operator sets a manager more senior than itself", aOp.MayReplaceManager(unmanaged, mgr, nil), nil},
		{"super sets a manager more senior than itself", aSuper.MayReplaceManager(unmanaged, mgr, nil), nil},
		{"operator replaces a more senior manager", aOp.MayClearManager(reportsToOwner, &owner), nil},
		{"super replaces a more senior manager", aSuper.MayClearManager(reportsToOwner, &owner), nil},
		{"operator approves in another tenant", aOp.MayApprove(unmanaged, p.Crm.Leads.Read), nil},
		{"operator assigns the Company Owner role in another tenant", aOp.MayAssignRole(unmanaged, ownerR), authority.ErrOwnershipAuthorityRequired},
		{"operator may not confer a platform-reserved name", aOp.MayChangeOverrides(unmanaged, authority.Overrides{Granted: grants(p.Platform.TenantsManage)}), authority.ErrGrantExceedsAuthority},
		{"operator may confer anything tenant.admin implies", aOp.MayChangeOverrides(unmanaged, authority.Overrides{Granted: grants(p.Crm.Leads.ReadAll, p.Tenants.Suspend)}), authority.ErrGrantExceedsAuthority},
		{"operator confers a tenant permission", aOp.MayChangeOverrides(unmanaged, authority.Overrides{Granted: grants(p.Crm.Leads.ReadAll)}), nil},
		{"operator on its own tenant's member follows rank", aOp.MayActOn(platformUser), authority.ErrInsufficientRank},
		{"operator creates in its own tenant follows rank", aOp.MayCreateRole(tP, 50, nil, nil), authority.ErrInsufficientRank},
		{"operator edits a role in its own tenant follows rank", aOp.MayEditRole(platformUserR, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrInsufficientRank},
		// exemption conditions
		{"platform.roles.manage alone exempts", aOpRolesOnly.MayActOn(unmanaged), nil},
		{"platform.users.manage alone exempts", aOpUsersOnly.MayActOn(unmanaged), nil},
		{"users.manage and roles.manage without the operator flag do not exempt", aNotOperator.MayActOn(unmanaged), authority.ErrNoAuthority},
		{"nor for a role edit", aNotOperator.MayEditRole(mgrR, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrNoAuthority},
		{"an operator without either manage permission is not exempt", act(opSelf.ID(), tP, rk(authority.RankNone), []string{p.Platform.TenantsView}, func(in *authority.ActorInput) { in.IsPlatformOperator = true }).MayActOn(unmanaged), authority.ErrNoAuthority},
		// ceiling
		{"an owner whose effective set lacks tenant.admin cannot confer it", aOwnerNoAdminPerm.MayChangeOverrides(unmanaged, authority.Overrides{Granted: grants(ta)}), authority.ErrGrantExceedsAuthority},
		{"an actor that holds a platform-reserved name still cannot confer it", aHoldsReserved.MayChangeOverrides(unmanaged, authority.Overrides{Granted: grants(p.Platform.TenantsManage)}), authority.ErrGrantExceedsAuthority},
		{"duplicates in a held set", aTL.MayChangeOverrides(unmanaged, authority.Overrides{Granted: grants(p.Crm.Leads.Read, p.Crm.Leads.Read)}), nil},
		{"duplicates in an unheld set", aTL.MayChangeOverrides(unmanaged, authority.Overrides{Granted: grants(p.Crm.Leads.Assign, p.Crm.Leads.Assign)}), authority.ErrGrantExceedsAuthority},
		{"a held name next to an unheld one", aTL.MayChangeOverrides(unmanaged, authority.Overrides{Granted: grants(p.Crm.Leads.Read, p.Crm.Leads.Assign)}), authority.ErrGrantExceedsAuthority},
		{"an owner confers tenant.admin", aOwner.MayChangeOverrides(unmanaged, authority.Overrides{Granted: grants(ta)}), nil},
		{"impersonation assigns a level-11 role containing tenant.admin", aImp.MayAssignRole(unmanaged, lvl11TA), authority.ErrGrantExceedsAuthority},
		{"impersonation assigns a level-11 role without it", aImp.MayAssignRole(unmanaged, mkRole(46, tA, "Plain 11", false, 11, false)), nil},
		// self and super-admin rules
		{"super self-approval", aSuper.MayApprove(superSelf, p.Crm.Leads.Read), authority.ErrSelfTarget},
		{"exempt operator on its own membership", aOp.MayActOn(opSelf), authority.ErrSelfTarget},
		{"exempt operator approving itself", aOp.MayApprove(opSelf, p.Crm.Leads.Read), authority.ErrSelfTarget},
		{"impersonation denies", aImp.MayDeny(unmanaged), authority.ErrImpersonationNotAllowed},
		{"impersonation approves", aImp.MayApprove(unmanaged, p.Crm.Leads.Read), authority.ErrImpersonationNotAllowed},
		{"a super-admin role cannot be edited by an owner", aOwner.MayEditRole(customSuperR, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"a super user edits a super-admin role", aSuper.MayEditRole(customSuperR, authority.NoLevelChange, authority.RoleHolders{}), nil},
		{"a system-default super-admin role is immutable even for a super user", aSuper.MayEditRole(superR, authority.NoLevelChange, authority.RoleHolders{}), role.ErrSystemDefault},
		{"an operator cannot edit a super-admin role", aOp.MayEditRole(customSuperR, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"an owner cannot assign a super-admin role", aOwner.MayAssignRole(unmanaged, superR), authority.ErrGrantExceedsAuthority},
		{"a super user assigns a super-admin role", aSuper.MayAssignRole(unmanaged, superR), nil},
		// self shortcuts: the rank claim may be older than the roles
		{"appointing oneself passes though the claim says a lower rank", aStaleSelf.MayReplaceManager(unmanaged, staleSelf, nil), nil},
		{"unlinking oneself passes though the claim says a lower rank", aStaleSelf.MayClearManager(reportsToStaleSelf, &staleSelf), nil},
		{"appointing a more senior non-self is refused", aStaleSelf.MayReplaceManager(unmanaged, mgr, nil), authority.ErrInsufficientRank},
		{"manager with rank above the claim is refused", aTL.MayReplaceManager(reportsToMgr, mgr, &mgr), authority.ErrInsufficientRank},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

func TestMayActOn_SuperAdminTargetOnlyBySuperUser(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	superR := mkRole(2, tA, "SuperAdmin", true, 0, true)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	superMember := mkMember(t, 12, tA, true, "", superR)
	aOwner := mkActor(t, authority.ActorInput{MembershipID: owner.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})
	aSuper := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	aOp := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	for _, m := range mismatches([]decision{
		{"owner on a super-admin member", aOwner.MayActOn(superMember), authority.ErrInsufficientRank},
		{"operator on a super-admin member", aOp.MayActOn(superMember), authority.ErrInsufficientRank},
		{"super on a super-admin member", aSuper.MayActOn(superMember), nil},
	}) {
		t.Error(m)
	}
}

func TestMemberOf_IgnoresDeletedRolesForFlagsAndRank(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	userR := mkRole(1, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	goneOwner := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(uid(2)), TenantID: tA, Name: role.SystemRoles.Tenant.CompanyOwner, IsSystemDefault: true,
		HierarchyLevel: 0, Permissions: []*permission.Permission{permission.FromConstant(p.Meta.TenantAdmin)}, CreatedAt: t0})
	goneSuper := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(uid(3)), TenantID: tA, Name: "SuperAdmin", IsSuperAdmin: true, CreatedAt: t0})
	stray := mkRole(4, tA, "Stray", false, 40, false)

	m := mkMembership(11, tA, true, "", userR, goneOwner, goneSuper)
	got, err := authority.MemberOf(m, []*role.Role{userR, goneOwner, goneSuper}, t0, activePerson())
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	if got.IsOwner() || got.IsSuperAdmin() || got.Rank() != authority.RankUser {
		t.Errorf("deleted roles leaked: owner=%v super=%v rank=%d", got.IsOwner(), got.IsSuperAdmin(), got.Rank())
	}
	// Same number of roles as assigned, but one is not an assigned role.
	if _, err := authority.MemberOf(m, []*role.Role{userR, goneOwner, stray}, t0, activePerson()); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("a stray role standing in for an assigned one: %v, want no authority", err)
	}
	left := mkMembership(12, tA, false, "", userR)
	if got, err := authority.MemberOf(left, []*role.Role{userR}, t0, activePerson()); err != nil || got.IsActive() {
		t.Errorf("left membership projected active: %+v, %v", got, err)
	}
	active := mkMembership(13, tA, true, "", userR)
	if got, err := authority.MemberOf(active, []*role.Role{userR}, t0, activePerson()); err != nil || !got.IsActive() {
		t.Errorf("active membership projected inactive: %+v, %v", got, err)
	}
}

func TestNewActor_RejectsInvalidCombinationsAndIDs(t *testing.T) {
	t.Parallel()
	id := memberid.ID(uid(1))
	for name, in := range map[string]authority.ActorInput{
		"impersonation with super user": {MembershipID: id, TenantID: tA, IsImpersonation: true, IsSuperUser: true},
		"impersonation with operator":   {MembershipID: id, TenantID: tA, IsImpersonation: true, IsPlatformOperator: true},
		"empty tenant id":               {MembershipID: id, TenantID: ""},
		"empty membership id":           {MembershipID: "", TenantID: tA},
		"nil-uuid tenant id":            {MembershipID: id, TenantID: "00000000-0000-0000-0000-000000000000"},
		"padded tenant id":              {MembershipID: id, TenantID: tenancy.ID(" " + string(tA))},
	} {
		_, err := authority.NewActor(in)
		if !errors.Is(err, authority.ErrNoAuthority) {
			t.Errorf("%s: %v, want no authority", name, err)
		}
	}
	hyphenless := strings.ReplaceAll(string(tA), "-", "")
	a, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(strings.ToUpper(strings.ReplaceAll(uid(1), "-", ""))), TenantID: tenancy.ID(hyphenless)})
	if err != nil || a.TenantID() != tA || a.MembershipID() != id {
		t.Errorf("hyphenless upper-case ids: %v, %s / %s", err, a.TenantID(), a.MembershipID())
	}
}

func TestRank_BoundariesOfTierClampAndDelta(t *testing.T) {
	t.Parallel()
	tiers := map[int]authority.Tier{0: authority.TierOwner, 1: authority.TierAdmin, 10: authority.TierAdmin, 11: authority.TierManager,
		20: authority.TierManager, 21: authority.TierTeamLead, 30: authority.TierTeamLead, 31: authority.TierUser, 99: authority.TierUser}
	for lvl, want := range tiers {
		if got := authority.Rank(lvl).Tier(); got != want {
			t.Errorf("Rank(%d).Tier() = %s, want %s", lvl, got, want)
		}
	}
	for in, want := range map[int]authority.Rank{-1: authority.RankNone, 0: authority.RankOwner, 1: 1, 98: 98, 99: authority.RankNone, 100: authority.RankNone} {
		if got := authority.ClampRank(in); got != want {
			t.Errorf("ClampRank(%d) = %d, want %d", in, got, want)
		}
	}
	for name, c := range map[string]struct {
		before, after []string
		want          string
	}{
		"nil and nil":      {nil, nil, "[]"},
		"identical":        {[]string{"a", "b"}, []string{"b", "a"}, "[]"},
		"disjoint":         {[]string{"b", "a"}, []string{"d", "c"}, "[a b c d]"},
		"added only":       {nil, []string{"x"}, "[x]"},
		"removed only":     {[]string{"x"}, nil, "[x]"},
		"duplicates fold":  {[]string{"a", "a"}, []string{"a", "b", "b"}, "[b]"},
		"one side differs": {[]string{"a", "b"}, []string{"b", "c"}, "[a c]"},
	} {
		got := authority.Delta(c.before, c.after)
		if got == nil || fmt.Sprint(got) != c.want {
			t.Errorf("Delta %s = %v (nil=%v), want %s and non-nil", name, got, got == nil, c.want)
		}
	}
	if got := authority.PermissionNames(nil); got == nil || len(got) != 0 {
		t.Errorf("PermissionNames(nil) = %v, want empty non-nil", got)
	}
}

type decision struct {
	name string
	got  error
	want error
}

// mismatches lists every case whose error is not the wanted sentinel (nil for "allowed").
func mismatches(cases []decision) []string {
	var out []string
	for _, c := range cases {
		if c.want == nil && c.got != nil || c.want != nil && !errors.Is(c.got, c.want) {
			out = append(out, fmt.Sprintf("%s: got %v, want %v", c.name, c.got, c.want))
		}
	}
	return out
}

func TestGuardLastOwner_CountsOnlyActiveOwnersOfTheSameTenant(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	ownerRB := mkRole(2, tB, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	rogueR := mkRole(3, tA, "Rogue", false, 0, false)
	adminR := mkRole(4, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	owner1 := mkMember(t, 11, tA, true, "", ownerR)
	owner2 := mkMember(t, 12, tA, true, "", ownerR)
	inactiveOwner := mkMember(t, 13, tA, false, "", ownerR)
	otherTenantOwner := mkMember(t, 14, tB, true, "", ownerRB)
	rogue := mkMember(t, 15, tA, true, "", rogueR)
	admin := mkMember(t, 16, tA, true, "", adminR)
	var zero authority.Member

	for _, m := range mismatches([]decision{
		{"nil list", authority.GuardLastOwner(owner1, nil), authority.ErrLastOwnerProtected},
		{"only the target", authority.GuardLastOwner(owner1, []authority.Member{owner1}), authority.ErrLastOwnerProtected},
		{"another active owner", authority.GuardLastOwner(owner1, []authority.Member{owner1, owner2}), nil},
		{"only an inactive owner besides", authority.GuardLastOwner(owner1, []authority.Member{owner1, inactiveOwner}), authority.ErrLastOwnerProtected},
		{"only another tenant's owner besides", authority.GuardLastOwner(owner1, []authority.Member{owner1, otherTenantOwner}), authority.ErrLastOwnerProtected},
		{"a level-0 custom holder is not an owner", authority.GuardLastOwner(owner1, []authority.Member{owner1, rogue}), authority.ErrLastOwnerProtected},
		{"a non-owner is not an owner", authority.GuardLastOwner(owner1, []authority.Member{owner1, admin}), authority.ErrLastOwnerProtected},
		{"zero members in the list are skipped", authority.GuardLastOwner(owner1, []authority.Member{zero, owner1}), authority.ErrLastOwnerProtected},
		{"an inactive sole owner is still the last owner", authority.GuardLastOwner(inactiveOwner, nil), authority.ErrLastOwnerProtected},
		{"an inactive owner beside an active one may go", authority.GuardLastOwner(inactiveOwner, []authority.Member{inactiveOwner, owner1}), nil},
		{"an inactive owner beside only another inactive one is protected", authority.GuardLastOwner(inactiveOwner, []authority.Member{inactiveOwner, mkMember(t, 17, tA, false, "", ownerR)}), authority.ErrLastOwnerProtected},
		{"non-owner target", authority.GuardLastOwner(admin, nil), nil},
		{"zero target", authority.GuardLastOwner(zero, []authority.Member{owner1, owner2}), authority.ErrNoAuthority},
	}) {
		t.Error(m)
	}
}

func TestMayChangeOverrides_ActsCeilingAndOwnerGuard(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Crm.Leads.Read)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	owner1 := mkMember(t, 11, tA, true, "", ownerR)
	owner2 := mkMember(t, 12, tA, true, "", ownerR)
	admin := mkMember(t, 13, tA, true, "", adminR)
	mgr := mkMember(t, 15, tA, true, "", mgrR)
	user := mkMember(t, 18, tA, true, "", userR)
	aOwner := mkActor(t, authority.ActorInput{MembershipID: owner1.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})
	aAdmin := mkActor(t, authority.ActorInput{MembershipID: admin.ID(), TenantID: tA, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	aMgr := mkActor(t, authority.ActorInput{MembershipID: mgr.ID(), TenantID: tA, Rank: rk(authority.RankManager), EffectivePermissions: []string{p.Crm.Leads.Read}})
	aSuper := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	ta := p.Meta.TenantAdmin

	for _, m := range mismatches([]decision{
		{"admin cannot touch an owner at all", aAdmin.MayChangeOverrides(owner1, authority.Overrides{Granted: grants(p.Crm.Leads.Read)}), authority.ErrInsufficientRank},
		{"manager grants a permission it does not hold", aMgr.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Crm.Leads.Assign)}), authority.ErrGrantExceedsAuthority},
		{"manager grants a held permission", aMgr.MayChangeOverrides(user, authority.Overrides{Granted: grants(p.Crm.Leads.Read)}), nil},
		{"admin grants tenant.admin", aAdmin.MayChangeOverrides(user, authority.Overrides{Granted: grants(ta)}), authority.ErrGrantExceedsAuthority},
		{"owner grants tenant.admin to a user", aOwner.MayChangeOverrides(user, authority.Overrides{Granted: grants(ta)}), nil},
		{"owner revokes tenant.admin from another owner", aOwner.MayChangeOverrides(owner2, authority.Overrides{Granted: grants(ta), Revoked: []string{ta}}), authority.ErrOwnerProtected},
		{"owner changes another owner's other overrides", aOwner.MayChangeOverrides(owner2, authority.Overrides{Granted: grants(p.Crm.Leads.Read), Revoked: []string{p.Crm.Leads.Read}}), nil},
		{"owner revokes tenant.admin override from an admin", aOwner.MayChangeOverrides(admin, authority.Overrides{Granted: grants(ta), Revoked: []string{ta}}), nil},
		{"the owner guard binds a super user too", aSuper.MayChangeOverrides(owner2, authority.Overrides{Granted: grants(ta), Revoked: []string{ta}}), authority.ErrOwnerProtected},
		{"empty change on a valid target", aAdmin.MayChangeOverrides(user, authority.Overrides{}), nil},
		{"unknown name in the delta", aAdmin.MayChangeOverrides(user, authority.Overrides{Granted: grants("nope")}), authority.ErrGrantExceedsAuthority},
		{"self", aAdmin.MayChangeOverrides(admin, authority.Overrides{Granted: grants(p.Crm.Leads.Read)}), authority.ErrSelfTarget},
	}) {
		t.Error(m)
	}
}

func TestMayDeactivate_ActsAndGuardsLastOwner(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	owner1 := mkMember(t, 11, tA, true, "", ownerR)
	owner2 := mkMember(t, 12, tA, true, "", ownerR)
	admin := mkMember(t, 13, tA, true, "", adminR)
	user := mkMember(t, 18, tA, true, "", userR)
	aOwner := mkActor(t, authority.ActorInput{MembershipID: owner1.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})
	aAdmin := mkActor(t, authority.ActorInput{MembershipID: admin.ID(), TenantID: tA, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	aSuper := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})

	for _, m := range mismatches([]decision{
		{"owner deactivates a user", aOwner.MayDeactivate(user, []authority.Member{owner1, owner2}), nil},
		{"admin cannot deactivate an owner (rank first)", aAdmin.MayDeactivate(owner1, []authority.Member{owner1}), authority.ErrInsufficientRank},
		{"owner deactivates the other owner while a third remains", aOwner.MayDeactivate(owner2, []authority.Member{owner1, owner2}), nil},
		{"the owner list must hold another active owner", aOwner.MayDeactivate(owner2, []authority.Member{owner2}), authority.ErrLastOwnerProtected},
		{"the sole owner cannot be deactivated by a super user", aSuper.MayDeactivate(owner1, []authority.Member{owner1}), authority.ErrLastOwnerProtected},
		{"nil owner list protects an owner", aSuper.MayDeactivate(owner1, nil), authority.ErrLastOwnerProtected},
		{"self", aAdmin.MayDeactivate(admin, nil), authority.ErrSelfTarget},
	}) {
		t.Error(m)
	}
}

func TestMayRevokeRole_GuardsLastOwnerOnTheOwnerRole(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	owner1 := mkMember(t, 11, tA, true, "", ownerR)
	owner2 := mkMember(t, 12, tA, true, "", ownerR)
	ownerAndMgr := mkMember(t, 14, tA, true, "", ownerR, mgrR)
	aOwner := mkActor(t, authority.ActorInput{MembershipID: owner1.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})

	for _, m := range mismatches([]decision{
		{"revoke the owner role while another owner remains", aOwner.MayRevokeRole(owner2, ownerR, []authority.Member{owner1, owner2}), nil},
		{"revoke the owner role from the last owner", aOwner.MayRevokeRole(owner2, ownerR, []authority.Member{owner2}), authority.ErrLastOwnerProtected},
		{"revoke the owner role with no owner list", aOwner.MayRevokeRole(owner2, ownerR, nil), authority.ErrLastOwnerProtected},
		{"revoke another role from the sole owner needs no guard", aOwner.MayRevokeRole(ownerAndMgr, mgrR, []authority.Member{ownerAndMgr}), nil},
	}) {
		t.Error(m)
	}
}

func TestMayDeactivateRole(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, true, 10, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Roles.Approve)
	tlR := mkRole(4, tA, role.SystemRoles.Tenant.TeamLead, false, 30, false, p.Crm.Leads.Read)
	custom := mkRole(6, tA, "Lead Router", false, 40, false, p.Crm.Leads.Assign)
	rogue := mkRole(7, tA, "Admin Lite", false, 40, false, p.Meta.TenantAdmin)
	foreign := mkRole(8, tB, "Foreign", false, 40, false)
	superR := mkRole(9, tA, "SuperAdmin", false, 40, true)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	admin := mkMember(t, 13, tA, true, "", adminR)
	mgr := mkMember(t, 15, tA, true, "", mgrR)
	aOwner := mkActor(t, authority.ActorInput{MembershipID: owner.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})
	aAdmin := mkActor(t, authority.ActorInput{MembershipID: admin.ID(), TenantID: tA, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	aMgr := mkActor(t, authority.ActorInput{MembershipID: mgr.ID(), TenantID: tA, Rank: rk(authority.RankManager), EffectivePermissions: []string{p.Crm.Leads.Read, p.Crm.Leads.ReadAll, p.Roles.Approve}})
	aSuper := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})

	for _, m := range mismatches([]decision{
		{"admin deletes a custom role it may confer", aAdmin.MayDeactivateRole(custom, authority.RoleHolders{}), nil},
		{"admin deletes a role carrying tenant.admin", aAdmin.MayDeactivateRole(rogue, authority.RoleHolders{}), authority.ErrGrantExceedsAuthority},
		{"owner deletes a role carrying tenant.admin", aOwner.MayDeactivateRole(rogue, authority.RoleHolders{}), nil},
		{"manager deletes a role with a permission it lacks", aMgr.MayDeactivateRole(custom, authority.RoleHolders{}), authority.ErrGrantExceedsAuthority},
		{"manager deletes a team lead role it holds the permissions of", aMgr.MayDeactivateRole(tlR, authority.RoleHolders{}), nil},
		{"system default roles are never deleted by the owner", aOwner.MayDeactivateRole(adminR, authority.RoleHolders{}), role.ErrSystemDefault},
		{"nor by a super user", aSuper.MayDeactivateRole(ownerR, authority.RoleHolders{}), role.ErrSystemDefault},
		{"another tenant's role", aAdmin.MayDeactivateRole(foreign, authority.RoleHolders{}), authority.ErrNoAuthority},
		{"a super-admin role needs a super user", aAdmin.MayDeactivateRole(superR, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"a super user deletes it", aSuper.MayDeactivateRole(superR, authority.RoleHolders{}), nil},
		{"nil role", aOwner.MayDeactivateRole(nil, authority.RoleHolders{}), authority.ErrNoAuthority},
	}) {
		t.Error(m)
	}
}

func TestMayReplaceAndClearManager(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Roles.Approve)
	tlR := mkRole(4, tA, role.SystemRoles.Tenant.TeamLead, false, 30, false, p.Roles.Approve)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	userRB := mkRole(25, tB, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	mgrRB := mkRole(26, tB, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	admin := mkMember(t, 13, tA, true, "", adminR)
	mgr := mkMember(t, 15, tA, true, "", mgrR)
	mgr2 := mkMember(t, 16, tA, true, "", mgrR)
	tl := mkMember(t, 17, tA, true, mgr.ID(), tlR)
	unmanaged := mkMember(t, 18, tA, true, "", userR)
	reportsToMgr := mkMember(t, 19, tA, true, mgr.ID(), userR)
	reportsToOwner := mkMember(t, 20, tA, true, owner.ID(), userR)
	foreignMgr := mkMember(t, 22, tB, true, "", mgrRB)
	foreignUser := mkMember(t, 23, tB, true, "", userRB)
	aAdmin := mkActor(t, authority.ActorInput{MembershipID: admin.ID(), TenantID: tA, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	aTL := mkActor(t, authority.ActorInput{MembershipID: tl.ID(), TenantID: tA, Rank: rk(authority.RankTeamLead), EffectivePermissions: []string{p.Roles.Approve}})

	for _, m := range mismatches([]decision{
		{"set a first manager", aAdmin.MayReplaceManager(unmanaged, mgr, nil), nil},
		{"replace a manager", aAdmin.MayReplaceManager(reportsToMgr, mgr2, &mgr), nil},
		{"clear a manager", aAdmin.MayClearManager(reportsToMgr, &mgr), nil},
		{"clear when there is none", aAdmin.MayClearManager(unmanaged, nil), nil},
		{"a current manager is required when the member has one", aAdmin.MayReplaceManager(reportsToMgr, mgr2, nil), authority.ErrNoAuthority},
		{"a current manager is required to clear", aAdmin.MayClearManager(reportsToMgr, nil), authority.ErrNoAuthority},
		{"the wrong current manager", aAdmin.MayReplaceManager(reportsToMgr, mgr2, &mgr2), authority.ErrNoAuthority},
		{"a current manager given for a member that has none", aAdmin.MayReplaceManager(unmanaged, mgr, &mgr2), authority.ErrNoAuthority},
		{"clear with a current manager the member does not have", aAdmin.MayClearManager(unmanaged, &mgr), authority.ErrNoAuthority},
		{"a more senior current manager blocks a team lead", aTL.MayReplaceManager(reportsToOwner, mgr, &owner), authority.ErrInsufficientRank},
		{"and blocks clearing", aTL.MayClearManager(reportsToOwner, &owner), authority.ErrInsufficientRank},
		{"cross-tenant manager is not eligible (422 class)", aAdmin.MayReplaceManager(unmanaged, foreignMgr, nil), authority.ErrManagerNotEligible},
		{"cross-tenant subordinate is out of authority", aAdmin.MayReplaceManager(foreignUser, mgr, nil), authority.ErrNoAuthority},
	}) {
		t.Error(m)
	}
}

// actorOf builds an actor for member m with the rank and effective permissions given.
func actorOf(t *testing.T, m authority.Member, rank authority.Rank, perms ...string) authority.Actor {
	t.Helper()
	return mkActor(t, authority.ActorInput{MembershipID: m.ID(), TenantID: m.TenantID(), Rank: rk(rank), EffectivePermissions: perms})
}

// TestMayCreateRole_TenantMustCanonicalise: I1 — an unparseable or nil tenant
// id never exempts anybody and never reaches the permission ceiling, for every
// actor (super users included); an upper-case spelling of the actor's own tenant is that tenant.
func TestMayCreateRole_TenantMustCanonicalise(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	op := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage, p.Platform.RolesManage}})
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	admin := mkMember(t, 13, tA, true, "", adminR)
	aAdmin := actorOf(t, admin, authority.RankAdmin, adminEffective()...)
	var zero authority.Actor
	nilUUID := tenancy.ID("00000000-0000-0000-0000-000000000000")

	var cases []decision
	for name, a := range map[string]authority.Actor{"operator": op, "super": super, "admin": aAdmin, "zero": zero} {
		for _, bad := range []tenancy.ID{"", nilUUID, "garbage", tenancy.ID(" " + tA.String()), tenancy.ID(tA.String() + "\n")} {
			cases = append(cases, decision{name + " creates in " + string(bad), a.MayCreateRole(bad, 11, []string{p.Meta.TenantAdmin}, nil), authority.ErrNoAuthority})
		}
	}
	cases = append(cases,
		decision{"operator, upper-case spelling of its own tenant, is not exempt", op.MayCreateRole(tenancy.ID(strings.ToUpper(tP.String())), 11, nil, nil), authority.ErrInsufficientRank},
		decision{"operator, canonical other tenant, is exempt", op.MayCreateRole(tB, 11, nil, nil), nil},
		decision{"super, upper-case other tenant, is exempt", super.MayCreateRole(tenancy.ID(strings.ToUpper(tB.String())), 11, nil, nil), nil},
	)
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestRoleDecisions_GarbageRoleTenantNeverExempts: the exemption helpers need a
// canonical tenant on the role too (a corrupt row is not "another tenant").
func TestRoleDecisions_GarbageRoleTenantNeverExempts(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	op := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	var cases []decision
	for _, bad := range []tenancy.ID{"", "garbage", "00000000-0000-0000-0000-000000000000"} {
		r := mkRole(41, bad, "Corrupt", false, 50, false, p.Crm.Leads.Read)
		for name, a := range map[string]authority.Actor{"operator": op, "super": super} {
			cases = append(cases,
				decision{name + " edits a role of tenant " + string(bad), a.MayEditRole(r, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrNoAuthority},
				decision{name + " replaces permissions of a role of tenant " + string(bad), a.MayReplaceRolePermissions(r, nil, authority.RoleHolders{}), authority.ErrNoAuthority},
				decision{name + " deletes a role of tenant " + string(bad), a.MayDeactivateRole(r, authority.RoleHolders{}), authority.ErrNoAuthority},
			)
		}
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestLevelZeroIsNeverMintedByAnyActor: I2 — create and re-level target [1, 99] for everybody.
func TestLevelZeroIsNeverMintedByAnyActor(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	aOwner := actorOf(t, owner, authority.RankOwner, adminEffective()...)
	aSuper := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	aOp := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage, p.Platform.RolesManage}})

	cases := []decision{
		{"owner creates level 0", aOwner.MayCreateRole(tA, 0, nil, nil), authority.ErrInsufficientRank},
		{"super creates level 0", aSuper.MayCreateRole(tA, 0, nil, nil), authority.ErrInsufficientRank},
		{"operator creates level 0 elsewhere", aOp.MayCreateRole(tA, 0, nil, nil), authority.ErrInsufficientRank},
		{"owner creates level 1", aOwner.MayCreateRole(tA, 1, nil, nil), nil},
		{"super creates level 1", aSuper.MayCreateRole(tA, 1, nil, nil), nil},
		{"owner re-levels to 0", aOwner.MayEditRole(mgrR, 0, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"super re-levels to 0", aSuper.MayEditRole(mgrR, 0, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"operator re-levels to 0", aOp.MayEditRole(mgrR, 0, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"owner re-levels to 1", aOwner.MayEditRole(mgrR, 1, authority.RoleHolders{}), nil},
		{"super re-levels to 1", aSuper.MayEditRole(mgrR, 1, authority.RoleHolders{}), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestOverridesAndRolePermissions_PolicyComputesTheDelta: I3 — callers hand over
// only the new state; the "before" comes from the member MemberOf loaded, and
// nothing the policy trusts is computed by the caller.
func TestOverridesAndRolePermissions_PolicyComputesTheDelta(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ta := p.Meta.TenantAdmin
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, ta)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	routerR := mkRole(6, tA, "Lead Router", false, 40, false, p.Crm.Leads.Assign, p.Crm.Leads.Read)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	owner2 := mkMember(t, 12, tA, true, "", ownerR)
	admin := mkMember(t, 13, tA, true, "", adminR)
	mgr := mkMember(t, 15, tA, true, "", mgrR)
	user := mkMember(t, 18, tA, true, "", userR)
	aOwner := actorOf(t, owner, authority.RankOwner, adminEffective()...)
	aAdmin := actorOf(t, admin, authority.RankAdmin, adminEffective()...)
	aMgr := actorOf(t, mgr, authority.RankManager, p.Crm.Leads.Read, p.Crm.Leads.ReadAll)
	aSuper := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	mgrHoldingTA := mkMember(t, 16, tA, true, "", mgrR)
	mgrGrantedTA := mkMemberOv(t, 19, tA, []membership.GrantedOverride{permanent(ta)}, nil, mgrR)
	mgrRevokedTA := mkMemberOv(t, 20, tA, nil, []string{ta}, mgrR)
	userGrantedAssign := mkMemberOv(t, 21, tA, []membership.GrantedOverride{permanent(p.Crm.Leads.Assign)}, nil, userR)
	userGrantedRead := mkMemberOv(t, 22, tA, []membership.GrantedOverride{permanent(p.Crm.Leads.Read)}, nil, userR)

	cases := []decision{
		// overrides: the ceiling is over what the replace adds or removes, measured
		// against the member's own snapshot
		{"admin strips tenant.admin from a member who holds it (granted)", aAdmin.MayChangeOverrides(mgrGrantedTA, authority.Overrides{}), authority.ErrGrantExceedsAuthority},
		{"admin lifts a tenant.admin revocation", aAdmin.MayChangeOverrides(mgrRevokedTA, authority.Overrides{}), authority.ErrGrantExceedsAuthority},
		{"admin adds a tenant.admin revocation", aAdmin.MayChangeOverrides(mgrHoldingTA, authority.Overrides{Revoked: []string{ta}}), authority.ErrGrantExceedsAuthority},
		{"owner strips tenant.admin from a manager", aOwner.MayChangeOverrides(mgrGrantedTA, authority.Overrides{}), nil},
		{"unchanged tenant.admin on both sides is no delta", aAdmin.MayChangeOverrides(mgrGrantedTA, authority.Overrides{Granted: grants(ta)}), nil},
		{"unchanged unheld grant is no delta", aMgr.MayChangeOverrides(userGrantedAssign, authority.Overrides{Granted: grants(p.Crm.Leads.Assign, p.Crm.Leads.Read)}), nil},
		{"adding an unheld grant", aMgr.MayChangeOverrides(userGrantedRead, authority.Overrides{Granted: grants(p.Crm.Leads.Read, p.Crm.Leads.Assign)}), authority.ErrGrantExceedsAuthority},
		{"removing an unheld grant", aMgr.MayChangeOverrides(userGrantedAssign, authority.Overrides{}), authority.ErrGrantExceedsAuthority},
		{"revoking an unheld permission", aMgr.MayChangeOverrides(user, authority.Overrides{Revoked: []string{p.Crm.Leads.Assign}}), authority.ErrGrantExceedsAuthority},
		{"owner may not end with tenant.admin revoked", aOwner.MayChangeOverrides(owner2, authority.Overrides{Revoked: []string{ta}}), authority.ErrOwnerProtected},
		{"the owner guard binds a super user", aSuper.MayChangeOverrides(owner2, authority.Overrides{Revoked: []string{ta}}), authority.ErrOwnerProtected},
		{"an owner already revoked stays refused", aOwner.MayChangeOverrides(mkMemberOv(t, 17, tA, nil, []string{ta}, ownerR), authority.Overrides{Revoked: []string{ta}}), authority.ErrOwnerProtected},

		// role permissions: delta of the stored set against the new set
		{"replace with the identical set (unheld names already on the role)", aMgr.MayReplaceRolePermissions(routerR, []string{p.Crm.Leads.Read, p.Crm.Leads.Assign}, authority.RoleHolders{}), nil},
		{"replace dropping an unheld name", aMgr.MayReplaceRolePermissions(routerR, []string{p.Crm.Leads.Read}, authority.RoleHolders{}), authority.ErrGrantExceedsAuthority},
		{"replace adding a held name", aMgr.MayReplaceRolePermissions(routerR, []string{p.Crm.Leads.Read, p.Crm.Leads.Assign, p.Crm.Leads.ReadAll}, authority.RoleHolders{}), nil},
		{"replace adding tenant.admin as admin", aAdmin.MayReplaceRolePermissions(routerR, []string{ta}, authority.RoleHolders{}), authority.ErrGrantExceedsAuthority},
		{"grant a name the role holds (no change)", aMgr.MayGrantRolePermission(routerR, p.Crm.Leads.Assign, authority.RoleHolders{}), nil},
		{"grant an unheld name", aMgr.MayGrantRolePermission(routerR, p.Crm.Leads.Manage, authority.RoleHolders{}), authority.ErrGrantExceedsAuthority},
		{"grant a held name", aMgr.MayGrantRolePermission(routerR, p.Crm.Leads.ReadAll, authority.RoleHolders{}), nil},
		{"grant an unknown name", aSuper.MayGrantRolePermission(routerR, "nope", authority.RoleHolders{}), authority.ErrGrantExceedsAuthority},
		{"revoke a name the role lacks (no change)", aMgr.MayRevokeRolePermission(routerR, p.Crm.Leads.Manage, authority.RoleHolders{}), nil},
		{"revoke an unheld name the role holds", aMgr.MayRevokeRolePermission(routerR, p.Crm.Leads.Assign, authority.RoleHolders{}), authority.ErrGrantExceedsAuthority},
		{"revoke a held name", aMgr.MayRevokeRolePermission(routerR, p.Crm.Leads.Read, authority.RoleHolders{}), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
	if got := authority.PermissionNames(routerR.Permissions()); len(got) != 2 {
		t.Errorf("policy mutated the role's permission names: %v", got)
	}
}

// TestSystemDefaultRolesAreImmutableForEveryActor: I5.
func TestSystemDefaultRolesAreImmutableForEveryActor(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ta := p.Meta.TenantAdmin
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, ta)
	mgrR := mkRole(3, tA, "Manager", false, 20, false)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	aOwner := actorOf(t, owner, authority.RankOwner, adminEffective()...)
	aSuper := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	aOp := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage, p.Platform.RolesManage}})
	sysChild := mkRole(7, tA, "System Child", true, 40, false)

	var cases []decision
	for name, a := range map[string]authority.Actor{"owner": aOwner, "super": aSuper, "operator": aOp} {
		cases = append(cases,
			decision{name + " renames", a.MayEditRole(ownerR, authority.NoLevelChange, authority.RoleHolders{}), role.ErrSystemDefault},
			decision{name + " re-levels", a.MayEditRole(ownerR, 5, authority.RoleHolders{}), role.ErrSystemDefault},
			decision{name + " replaces permissions", a.MayReplaceRolePermissions(ownerR, nil, authority.RoleHolders{}), role.ErrSystemDefault},
			decision{name + " grants", a.MayGrantRolePermission(ownerR, p.Crm.Leads.Read, authority.RoleHolders{}), role.ErrSystemDefault},
			decision{name + " revokes tenant.admin", a.MayRevokeRolePermission(ownerR, ta, authority.RoleHolders{}), role.ErrSystemDefault},
			decision{name + " deletes", a.MayDeactivateRole(ownerR, authority.RoleHolders{}), role.ErrSystemDefault},
			decision{name + " sets the parent of a system role", a.MaySetRoleParent(sysChild, mgrR), role.ErrSystemDefault},
		)
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestApproval_AdminTierApprovesEverythingRequestable: the owner's ruling —
// "if the manager is not there, admin can see through everything and approve everything".
func TestApproval_AdminTierApprovesEverythingRequestable(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false) // no tenant.admin: an existing tenant's Administrator
	seniorAdminR := mkRole(9, tA, "Senior Admin", false, 5, false)
	almostR := mkRole(8, tA, "Almost Manager", false, 11, false)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Crm.Leads.Read, p.Roles.Approve)
	tlR := mkRole(4, tA, role.SystemRoles.Tenant.TeamLead, false, 30, false, p.Crm.Leads.Read, p.Roles.Approve)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)

	owner := mkMember(t, 11, tA, true, "", ownerR)
	owner2 := mkMember(t, 12, tA, true, "", ownerR)
	admin := mkMember(t, 13, tA, true, "", adminR)
	admin2 := mkMember(t, 14, tA, true, "", adminR)
	seniorAdmin := mkMember(t, 20, tA, true, "", seniorAdminR)
	almost := mkMember(t, 21, tA, true, "", almostR)
	mgr := mkMember(t, 15, tA, true, "", mgrR)
	otherMgr := mkMember(t, 16, tA, true, "", mgrR)
	tl := mkMember(t, 17, tA, true, mgr.ID(), tlR)
	user := mkMember(t, 18, tA, true, tl.ID(), userR)
	stranger := mkMember(t, 19, tA, true, otherMgr.ID(), userR)

	aOwner := actorOf(t, owner, authority.RankOwner, p.Meta.TenantAdmin)
	aAdminNoTA := actorOf(t, admin, authority.RankAdmin) // holds nothing: no tenant.admin, no crm
	aSeniorAdmin := actorOf(t, seniorAdmin, authority.Rank(5))
	aAlmost := actorOf(t, almost, authority.Rank(11), p.Roles.Approve, p.Crm.Leads.Read, p.Crm.Leads.Assign)
	aMgr := actorOf(t, mgr, authority.RankManager, p.Roles.Approve, p.Crm.Leads.Read)
	aMgrNoApprove := actorOf(t, mgr, authority.RankManager, p.Crm.Leads.Read)
	aTL := actorOf(t, tl, authority.RankTeamLead, p.Roles.Approve, p.Crm.Leads.Read)
	aImpAdmin := mkActor(t, authority.ActorInput{MembershipID: admin.ID(), TenantID: tA, Rank: rk(authority.RankAdmin), IsImpersonation: true})

	cases := []decision{
		{"admin without tenant.admin approves a user's request", aAdminNoTA.MayApprove(user, p.Crm.Leads.Assign), nil},
		{"admin without tenant.admin denies a user's request", aAdminNoTA.MayDeny(user), nil},
		{"admin approves a stranger's request (no manager link)", aAdminNoTA.MayApprove(stranger, p.Crm.Leads.Assign), nil},
		{"admin approves a manager's request", aAdminNoTA.MayApprove(mgr, p.Crm.Leads.Assign), nil},
		{"admin approves a peer admin", aAdminNoTA.MayApprove(admin2, p.Crm.Leads.Read), authority.ErrInsufficientRank},
		{"admin denies a peer admin", aAdminNoTA.MayDeny(admin2), authority.ErrInsufficientRank},
		{"admin approves an owner", aAdminNoTA.MayApprove(owner, p.Crm.Leads.Read), authority.ErrInsufficientRank},
		{"owner approves an admin", aOwner.MayApprove(admin, p.Crm.Leads.Assign), nil},
		{"owner approves another owner", aOwner.MayApprove(owner2, p.Crm.Leads.Read), authority.ErrInsufficientRank},
		{"owner denies another owner", aOwner.MayDeny(owner2), authority.ErrInsufficientRank},
		{"admin-tier custom role (rank 5) approves", aSeniorAdmin.MayApprove(user, p.Crm.Leads.Assign), nil},
		{"rank 11 is manager tier: not a reporting line, no approval", aAlmost.MayApprove(stranger, p.Crm.Leads.Read), authority.ErrNotApprover},
		{"admin may not approve tenant.admin", aAdminNoTA.MayApprove(user, p.Meta.TenantAdmin), authority.ErrGrantExceedsAuthority},
		{"admin may not approve a platform-reserved name", aAdminNoTA.MayApprove(user, p.Platform.TenantsManage), authority.ErrGrantExceedsAuthority},
		{"admin may not approve an unknown name", aAdminNoTA.MayApprove(user, "nope"), authority.ErrGrantExceedsAuthority},
		{"an impersonating admin never approves", aImpAdmin.MayApprove(user, p.Crm.Leads.Read), authority.ErrImpersonationNotAllowed},
		{"an admin never approves their own request", aAdminNoTA.MayApprove(admin, p.Crm.Leads.Read), authority.ErrSelfTarget},

		// manager and team lead path unchanged
		{"manager who is not the requester's manager", aMgr.MayApprove(stranger, p.Crm.Leads.Read), authority.ErrNotApprover},
		{"manager approves a report's request for a held permission", aMgr.MayApprove(tl, p.Crm.Leads.Read), nil},
		{"manager for a permission it does not hold", aMgr.MayApprove(tl, p.Crm.Leads.Assign), authority.ErrGrantExceedsAuthority},
		{"manager without roles.approve", aMgrNoApprove.MayApprove(tl, p.Crm.Leads.Read), authority.ErrNotApprover},
		{"team lead for its own report, held permission", aTL.MayApprove(user, p.Crm.Leads.Read), nil},
		{"team lead for its own report, permission not held", aTL.MayApprove(user, p.Crm.Leads.Assign), authority.ErrGrantExceedsAuthority},
		{"team lead denies its own report", aTL.MayDeny(user), nil},
		{"team lead for someone else's report", aTL.MayApprove(stranger, p.Crm.Leads.Read), authority.ErrNotApprover},
		{"team lead for their own manager", aTL.MayApprove(mgr, p.Crm.Leads.Read), authority.ErrInsufficientRank},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestManagerHierarchy_PeerManagerCannotTakeOverAReport: strict hierarchy — to
// replace or clear someone's manager the actor is that manager or outranks it.
func TestManagerHierarchy_PeerManagerCannotTakeOverAReport(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	admin := mkMember(t, 13, tA, true, "", adminR)
	mgrA := mkMember(t, 31, tA, true, "", mgrR)
	mgrB := mkMember(t, 32, tA, true, "", mgrR)
	report := mkMember(t, 33, tA, true, mgrB.ID(), userR)
	aMgrA := actorOf(t, mgrA, authority.RankManager)
	aMgrB := actorOf(t, mgrB, authority.RankManager)
	aAdmin := actorOf(t, admin, authority.RankAdmin, adminEffective()...)

	cases := []decision{
		{"peer manager takes the report (replace)", aMgrA.MayReplaceManager(report, mgrA, &mgrB), authority.ErrInsufficientRank},
		{"peer manager clears the report's manager", aMgrA.MayClearManager(report, &mgrB), authority.ErrInsufficientRank},
		{"the manager gives the report to a more senior manager", aMgrB.MayReplaceManager(report, mgrB, &mgrB), nil},
		{"the manager clears its own report", aMgrB.MayClearManager(report, &mgrB), nil},
		{"an admin strictly outranks the manager", aAdmin.MayReplaceManager(report, mgrA, &mgrB), nil},
		{"an admin clears a manager's report", aAdmin.MayClearManager(report, &mgrB), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestDeletedRoles: M3.
func TestDeletedRoles(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	goneLow := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(uid(40)), TenantID: tA, Name: "Gone", HierarchyLevel: 60, CreatedAt: t0,
		Permissions: []*permission.Permission{permission.FromConstant(p.Meta.TenantAdmin)}})
	goneHigh := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(uid(41)), TenantID: tA, Name: "Gone Senior", HierarchyLevel: 5, CreatedAt: t0})
	goneParent := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(uid(42)), TenantID: tA, Name: "Gone Parent", HierarchyLevel: 5, CreatedAt: t0})

	admin := mkMember(t, 13, tA, true, "", adminR)
	holder := mkMember(t, 18, tA, true, "", userR, goneLow, goneHigh)
	aAdmin := actorOf(t, admin, authority.RankAdmin, adminEffective()...)

	cases := []decision{
		{"assigning a deleted role", aAdmin.MayAssignRole(holder, goneLow), role.ErrInactive},
		{"revoking a deleted role needs rank only, not the ceiling (it carries tenant.admin)", aAdmin.MayRevokeRole(holder, goneLow, nil), nil},
		{"revoking a deleted role above the actor's rank is still refused on rank", aAdmin.MayRevokeRole(holder, goneHigh, nil), authority.ErrInsufficientRank},
		{"revoking a deleted role from a peer refused on rank", aAdmin.MayRevokeRole(mkMember(t, 19, tA, true, "", adminR), goneLow, nil), authority.ErrInsufficientRank},
		{"a deleted parent on set", aAdmin.MaySetRoleParent(userR, goneParent), authority.ErrRoleParentNotEligible},
		{"a deleted parent on create", aAdmin.MayCreateRole(tA, 50, nil, goneParent), authority.ErrRoleParentNotEligible},
		{"a live parent on set", aAdmin.MaySetRoleParent(userR, mgrR), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestMayCreateRole_Parent: M7 — create-with-parent is one decision.
func TestMayCreateRole_Parent(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	legacyZero := mkRole(9, tA, "Legacy Zero", false, 0, false) // custom role stored at level 0: it ranks as the user tier (50)
	foreignMgr := mkRole(10, tB, "Foreign Manager", false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	aOwner := actorOf(t, owner, authority.RankOwner, adminEffective()...)

	cases := []decision{
		{"parent more senior than the new level", aOwner.MayCreateRole(tA, 30, nil, mgrR), nil},
		{"parent at the same level", aOwner.MayCreateRole(tA, 20, nil, mgrR), authority.ErrRoleParentNotEligible},
		{"parent more junior", aOwner.MayCreateRole(tA, 10, nil, mgrR), authority.ErrRoleParentNotEligible},
		{"parent from another tenant", aOwner.MayCreateRole(tA, 30, nil, foreignMgr), authority.ErrNoAuthority},
		{"no parent", aOwner.MayCreateRole(tA, 30, nil, nil), nil},
		{"a level-0 custom parent ranks as 50: a level-2 child is not below it", aOwner.MayCreateRole(tA, 2, nil, legacyZero), authority.ErrRoleParentNotEligible},
		{"a level-0 custom parent with a level-50 child", aOwner.MayCreateRole(tA, 50, nil, legacyZero), authority.ErrRoleParentNotEligible},
		{"a level-0 custom parent with a level-51 child", aOwner.MayCreateRole(tA, 51, nil, legacyZero), nil},
		{"set: a level-0 custom parent with a level-1 child", aOwner.MaySetRoleParent(mkRole(11, tA, "Level One", false, 1, false), legacyZero), authority.ErrRoleParentNotEligible},
		{"set: a level-0 custom parent with a user child", aOwner.MaySetRoleParent(userR, legacyZero), authority.ErrRoleParentNotEligible},
		{"set: a level-0 custom parent with a level-60 child", aOwner.MaySetRoleParent(mkRole(12, tA, "Level Sixty", false, 60, false), legacyZero), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestMemberOf_PersonActive: M4 — a member whose person cannot act is not active.
func TestMemberOf_PersonActive(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)

	suspendedOwner, err := authority.MemberOf(mkMembership(11, tA, true, "", ownerR), []*role.Role{ownerR}, t0, suspendedPerson())
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	suspendedOwner2, err := authority.MemberOf(mkMembership(16, tA, true, "", ownerR), []*role.Role{ownerR}, t0, suspendedPerson())
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	liveOwner := mkMember(t, 12, tA, true, "", ownerR)
	otherOwner := mkMember(t, 13, tA, true, "", ownerR)
	suspendedMgr, err := authority.MemberOf(mkMembership(14, tA, true, "", mgrR), []*role.Role{mgrR}, t0, suspendedPerson())
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	liveMgr := mkMember(t, 15, tA, true, "", mgrR)
	user := mkMember(t, 18, tA, true, "", userR)
	admin := mkMember(t, 19, tA, true, "", adminR)
	aAdmin := actorOf(t, admin, authority.RankAdmin, adminEffective()...)

	if suspendedOwner.IsActive() || !liveOwner.IsActive() {
		t.Errorf("IsActive: suspended person %v, live person %v", suspendedOwner.IsActive(), liveOwner.IsActive())
	}
	cases := []decision{
		{"the only other owner's person is suspended: last owner", authority.GuardLastOwner(liveOwner, []authority.Member{liveOwner, suspendedOwner}), authority.ErrLastOwnerProtected},
		{"a live other owner remains", authority.GuardLastOwner(liveOwner, []authority.Member{liveOwner, suspendedOwner, otherOwner}), nil},
		{"a suspended sole owner is still the last owner", authority.GuardLastOwner(suspendedOwner, []authority.Member{suspendedOwner}), authority.ErrLastOwnerProtected},
		{"a suspended owner with a live other owner may go", authority.GuardLastOwner(suspendedOwner, []authority.Member{suspendedOwner, liveOwner}), nil},
		{"a suspended owner whose only other owner is suspended too is protected", authority.GuardLastOwner(suspendedOwner, []authority.Member{suspendedOwner, suspendedOwner2}), authority.ErrLastOwnerProtected},
		{"a manager whose person is suspended is not eligible", aAdmin.MayReplaceManager(user, suspendedMgr, nil), authority.ErrManagerNotEligible},
		{"a live manager is eligible", aAdmin.MayReplaceManager(user, liveMgr, nil), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestSameTenantIsCanonical: a role or member whose tenant is spelled differently
// is the same tenant; an operator is NOT exempt inside its own tenant.
func TestSameTenantIsCanonical(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	op := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage, p.Platform.RolesManage}})
	upperOwn := mkRole(41, tenancy.ID(strings.ToUpper(tP.String())), "Own Manager", false, 20, false)
	braced := mkRole(42, tenancy.ID("{"+tP.String()+"}"), "Own Braced", false, 20, false)
	other := mkRole(43, tB, "Other Manager", false, 20, false)

	cases := []decision{
		{"operator edits a role of its own tenant spelled in upper case: follows rank", op.MayEditRole(upperOwn, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"operator edits a role of its own tenant spelled with braces", op.MayEditRole(braced, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"operator deletes a role of its own tenant in upper case", op.MayDeactivateRole(upperOwn, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"operator edits another tenant's role", op.MayEditRole(other, authority.NoLevelChange, authority.RoleHolders{}), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestNilRoleNeverPanics: every decision that takes a role answers no authority for nil.
func TestNilRoleNeverPanics(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	admin := mkMember(t, 13, tA, true, "", adminR)
	user := mkMember(t, 18, tA, true, "", userR)
	aAdmin := actorOf(t, admin, authority.RankAdmin, adminEffective()...)

	cases := []decision{
		{"assign nil", aAdmin.MayAssignRole(user, nil), authority.ErrNoAuthority},
		{"revoke nil", aAdmin.MayRevokeRole(user, nil, nil), authority.ErrNoAuthority},
		{"edit nil", aAdmin.MayEditRole(nil, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrNoAuthority},
		{"replace permissions of nil", aAdmin.MayReplaceRolePermissions(nil, nil, authority.RoleHolders{}), authority.ErrNoAuthority},
		{"grant on nil", aAdmin.MayGrantRolePermission(nil, "crm.leads.read", authority.RoleHolders{}), authority.ErrNoAuthority},
		{"revoke on nil", aAdmin.MayRevokeRolePermission(nil, "crm.leads.read", authority.RoleHolders{}), authority.ErrNoAuthority},
		{"delete nil", aAdmin.MayDeactivateRole(nil, authority.RoleHolders{}), authority.ErrNoAuthority},
		{"set parent of nil child", aAdmin.MaySetRoleParent(nil, userR), authority.ErrNoAuthority},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestLegacyLevelZeroCustomRole: a custom role stored at level 0 ranks as the
// user tier (fail closed); an owner repairs it, and an admin outranks it.
func TestLegacyLevelZeroCustomRole(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	legacy := mkRole(9, tA, "Legacy Zero", false, 0, false, p.Crm.Leads.Read)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	admin := mkMember(t, 13, tA, true, "", adminR)
	holder := mkMember(t, 14, tA, true, "", legacy)
	aOwner := actorOf(t, owner, authority.RankOwner, adminEffective()...)
	aAdmin := actorOf(t, admin, authority.RankAdmin, adminEffective()...)
	userR := mkRole(3, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	user := mkMember(t, 15, tA, true, "", userR)
	aUser := actorOf(t, user, authority.RankUser, adminEffective()...)

	cases := []decision{
		{"owner renames a legacy level-0 role", aOwner.MayEditRole(legacy, authority.NoLevelChange, authority.RoleHolders{}), nil},
		{"owner re-levels a legacy level-0 role into the ladder", aOwner.MayEditRole(legacy, 5, authority.RoleHolders{}), nil},
		{"owner deletes a legacy level-0 role", aOwner.MayDeactivateRole(legacy, authority.RoleHolders{}), nil},
		{"admin edits a legacy level-0 role (it ranks as the user tier)", aAdmin.MayEditRole(legacy, authority.NoLevelChange, authority.RoleHolders{}), nil},
		{"a user-tier actor may not touch it", aUser.MayEditRole(legacy, authority.NoLevelChange, authority.RoleHolders{}), authority.ErrInsufficientRank},
		{"admin may not assign it", aAdmin.MayAssignRole(admin, legacy), authority.ErrSelfTarget},
		{"owner assigns it", aOwner.MayAssignRole(admin, legacy), nil},
		{"admin acts on its holder (ranks as the user tier)", aAdmin.MayActOn(holder), nil},
		{"a user-tier actor may not act on its holder", aUser.MayActOn(holder), authority.ErrInsufficientRank},
		{"owner acts on its holder", aOwner.MayActOn(holder), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
	if holder.Rank() != authority.RankUser || holder.IsOwner() {
		t.Errorf("legacy level-0 holder: rank %d owner %v, want rank %d and not an owner", holder.Rank(), holder.IsOwner(), authority.RankUser)
	}
}

// TestOutOfRangeRoleLevelsRankNone: a negative or oversized stored level is no rank at all.
func TestOutOfRangeRoleLevelsRankNone(t *testing.T) {
	t.Parallel()
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, permission.IdentityPermissions.Meta.TenantAdmin)
	negative := mkRole(20, tA, "Negative", false, -5, false)
	huge := mkRole(21, tA, "Huge", false, 150, false)
	admin := mkMember(t, 13, tA, true, "", adminR)
	holder := mkMember(t, 14, tA, true, "", negative)
	aAdmin := actorOf(t, admin, authority.RankAdmin, adminEffective()...)

	if got := authority.RankOf([]*role.Role{negative}); got != authority.RankNone {
		t.Errorf("RankOf(level -5) = %d, want RankNone", got)
	}
	if got := authority.RankOf([]*role.Role{huge, negative}); got != authority.RankNone {
		t.Errorf("RankOf(level 150, -5) = %d, want RankNone", got)
	}
	if holder.Rank() != authority.RankNone {
		t.Errorf("holder of a negative-level role ranks %d, want RankNone", holder.Rank())
	}
	cases := []decision{
		{"admin edits a negative-level role (it is the weakest)", aAdmin.MayEditRole(negative, authority.NoLevelChange, authority.RoleHolders{}), nil},
		{"admin assigns a negative-level role", aAdmin.MayAssignRole(holder, negative), nil},
		{"a negative-level role is not a valid parent", aAdmin.MaySetRoleParent(huge, negative), authority.ErrRoleParentNotEligible},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestSuperAdminSystemRoleHolderIsNotAnOwner: a system-default super-admin role
// at level 0 is not CompanyOwner.
func TestSuperAdminSystemRoleHolderIsNotAnOwner(t *testing.T) {
	t.Parallel()
	superR := mkRole(7, tA, "SuperAdmin", true, 0, true)
	holder := mkMember(t, 23, tA, true, "", superR)
	if holder.IsOwner() || !holder.IsSuperAdmin() {
		t.Errorf("super-admin holder: owner=%v superAdmin=%v, want a super admin who is not an owner", holder.IsOwner(), holder.IsSuperAdmin())
	}
	if holder.Rank() != authority.RankUser {
		t.Errorf("super-admin holder at level 0 ranks %d, want %d (level 0 counts only on the CompanyOwner role)", holder.Rank(), authority.RankUser)
	}
	// Bootstrap and the data migration store the SuperAdmin role at level 1.
	migrated := mkMember(t, 24, tA, true, "", mkRole(8, tA, "SuperAdmin", true, 1, true))
	if migrated.Rank() != 1 {
		t.Errorf("super-admin holder at level 1 ranks %d, want 1", migrated.Rank())
	}
	if err := authority.GuardLastOwner(holder, nil); err != nil {
		t.Errorf("a non-owner target is never the last owner: %v", err)
	}
}

// TestNewActor_TenantAdminDoesNotExpandToPlatformNames: holding tenant.admin
// must not make an operator "exempt" (platform.users.manage is reserved).
func TestNewActor_TenantAdminDoesNotExpandToPlatformNames(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	userR := mkRole(25, tB, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	foreign := mkMember(t, 22, tB, true, "", userR)
	withAdmin := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Meta.TenantAdmin}})
	withManage := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	cases := []decision{
		{"operator holding only tenant.admin is not exempt in another tenant", withAdmin.MayActOn(foreign), authority.ErrNoAuthority},
		{"operator holding platform.users.manage is exempt", withManage.MayActOn(foreign), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// TestMemberOf_MalformedIdsNeverMatchEachOther: two unparseable ids ("" and "")
// are not "the same role".
func TestMemberOf_MalformedIdsNeverMatchEachOther(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]string{"empty": "", "garbage": "garbage", "nil uuid": "00000000-0000-0000-0000-000000000000"} {
		r := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(id), TenantID: tA, Name: "Odd", HierarchyLevel: 50, CreatedAt: t0, IsActive: true})
		both := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(11)), PersonID: person.ID(uid(511)), TenantID: tA, Status: membership.StatusActive, JoinedAt: t0, RoleAssignments: []role.ID{role.ID(id)}})
		if got, err := authority.MemberOf(both, []*role.Role{r}, t0, activePerson()); !errors.Is(err, authority.ErrNoAuthority) || got.Valid() {
			t.Errorf("%s on both sides: (%+v, %v), want invalid and no authority", name, got, err)
		}
		assignedOnly := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(12)), PersonID: person.ID(uid(512)), TenantID: tA, Status: membership.StatusActive, JoinedAt: t0, RoleAssignments: []role.ID{role.ID(id)}})
		good := mkRole(5, tA, "Good", false, 50, false)
		if _, err := authority.MemberOf(assignedOnly, []*role.Role{good}, t0, activePerson()); !errors.Is(err, authority.ErrNoAuthority) {
			t.Errorf("%s assigned, a different role loaded: %v, want no authority", name, err)
		}
		loadedOnly := mkMembership(13, tA, true, "", good)
		if _, err := authority.MemberOf(loadedOnly, []*role.Role{good, r}, t0, activePerson()); !errors.Is(err, authority.ErrNoAuthority) {
			t.Errorf("%s loaded, not assigned: %v, want no authority", name, err)
		}
	}
}

// adminMustHoldNames is the authority-and-money set an Admin-tier approver may
// approve only while holding it (restated here on purpose: the test pins the
// list, the policy owns it).
func adminMustHoldNames() map[string]bool {
	p := permission.IdentityPermissions
	out := map[string]bool{}
	for _, n := range []string{
		p.Roles.Create, p.Roles.Update, p.Roles.Manage, p.Roles.Assign, p.Roles.Revoke, p.Roles.Approve,
		p.Users.UpdatePermissions,
		p.Tenants.Update, p.Tenants.UpdateSettings,
		p.Marketplace.Leads.Purchase, p.Marketplace.Wallet.Read, p.Orders.Payments.Record, p.Orders.WriteOffs.Approve,
		p.Purchase.Payments.Record, p.Purchase.Bills.AcceptVariance,
		// visibility and the right to ask (hierarchy round 5)
		p.Meta.RequestPermissionElevation, p.Users.View, p.Roles.View, p.Tenants.View, p.Tenants.ViewAudit,
		p.Crm.Leads.ReadAll, p.Tasks.WorkItems.ReadAll,
		p.Orders.Payments.Read, p.Orders.Invoices.Read,
	} {
		out[n] = true
	}
	return out
}

// TestApproval_AdminMustHoldAuthorityAndMoney: an Admin approves day-to-day
// work without holding it, but must hold every permission in the
// authority-and-money set. Every requestable permission is checked on both
// sides of the list.
func TestApproval_AdminMustHoldAuthorityAndMoney(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false)
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	admin := mkMember(t, 13, tA, true, "", adminR)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	user := mkMember(t, 18, tA, true, "", userR)
	aAdminHoldsNothing := actorOf(t, admin, authority.RankAdmin)
	aOwner := actorOf(t, owner, authority.RankOwner, p.Meta.TenantAdmin)

	list := adminMustHoldNames()
	inList, outOfList := 0, 0
	for _, perm := range permission.All() {
		n := perm.Name()
		if !permission.IsRequestable(n) {
			if list[n] && !permission.IsPlatformManagedRole(n) {
				t.Errorf("%s is in the must-hold list but is not requestable", n)
			}
			continue
		}
		heldAdmin := actorOf(t, admin, authority.RankAdmin, n) // an Admin that holds exactly this permission
		if authority.IsAdminTierOnly(n) {
			// Owner ruling 2026-11-21: identity.users.create is not approvable for a
			// requester below the Administrator tier by anyone (this requester is rank 50).
			for who, a := range map[string]authority.Actor{"admin without it": aAdminHoldsNothing, "admin with it": heldAdmin, "owner": aOwner} {
				if err := a.MayApprove(user, n); !errors.Is(err, authority.ErrAdminTierOnly) {
					t.Errorf("%s approves %s for a rank-50 requester: %v, want ErrAdminTierOnly", who, n, err)
				}
			}
			outOfList++
			continue
		}
		if list[n] {
			inList++
			if err := aAdminHoldsNothing.MayApprove(user, n); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
				t.Errorf("admin without %s approves it: %v, want ErrGrantExceedsAuthority", n, err)
			}
			if err := heldAdmin.MayApprove(user, n); err != nil {
				t.Errorf("admin holding %s is refused: %v", n, err)
			}
		} else {
			outOfList++
			if err := aAdminHoldsNothing.MayApprove(user, n); err != nil {
				t.Errorf("admin without %s is refused day-to-day work: %v", n, err)
			}
		}
		if err := aOwner.MayApprove(user, n); err != nil {
			t.Errorf("owner approving %s: %v", n, err)
		}
	}
	// The three platform-managed role names sit on the list but are not requestable (ADR 0073 addendum).
	if inList != len(list)-3 || outOfList == 0 {
		t.Fatalf("catalogue coverage: %d of %d list names seen, %d outside", inList, len(list), outOfList)
	}
	// Deny never needs the permission.
	if err := aAdminHoldsNothing.MayDeny(user); err != nil {
		t.Errorf("admin denies: %v", err)
	}
}

// TestOverrides_SnapshotDecidesNotTheCaller: the "before" is what MemberOf
// loaded. A member holds a 7-day grant of X; an actor who outranks the member
// but does not hold X sends the same list back with X permanent (or later):
// that is a change to X, so the ceiling applies. The same list with the same
// expiry is no change.
func TestOverrides_SnapshotDecidesNotTheCaller(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x := p.Crm.Leads.Assign
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	mgr := mkMember(t, 15, tA, true, "", mgrR)
	aMgr := actorOf(t, mgr, authority.RankManager, p.Crm.Leads.Read) // outranks the target, does not hold X

	week := t0.Add(7 * 24 * time.Hour)
	timed := mkMemberOv(t, 18, tA, []membership.GrantedOverride{{Permission: permission.FromConstant(x), ExpiresAt: week}}, nil, userR)
	expired := mkMemberOv(t, 19, tA, []membership.GrantedOverride{{Permission: permission.FromConstant(x), ExpiresAt: t0.Add(-time.Hour)}}, nil, userR)
	boundary := mkMemberOv(t, 20, tA, []membership.GrantedOverride{{Permission: permission.FromConstant(x), ExpiresAt: t0}}, nil, userR) // expires exactly now: expired
	permanentX := mkMemberOv(t, 21, tA, []membership.GrantedOverride{permanent(x)}, nil, userR)

	cases := []decision{
		{"same list, same expiry: no change", aMgr.MayChangeOverrides(timed, authority.Overrides{Granted: []authority.Override{{Name: x, ExpiresAt: week}}}), nil},
		{"same list sent back permanent: the grant is extended", aMgr.MayChangeOverrides(timed, authority.Overrides{Granted: grants(x)}), authority.ErrGrantExceedsAuthority},
		{"expiry pushed later", aMgr.MayChangeOverrides(timed, authority.Overrides{Granted: []authority.Override{{Name: x, ExpiresAt: week.Add(time.Hour)}}}), authority.ErrGrantExceedsAuthority},
		{"expiry pulled earlier is a change too", aMgr.MayChangeOverrides(timed, authority.Overrides{Granted: []authority.Override{{Name: x, ExpiresAt: week.Add(-time.Hour)}}}), authority.ErrGrantExceedsAuthority},
		{"the grant dropped", aMgr.MayChangeOverrides(timed, authority.Overrides{}), authority.ErrGrantExceedsAuthority},
		{"two entries for X with different expiries", aMgr.MayChangeOverrides(timed, authority.Overrides{Granted: []authority.Override{{Name: x, ExpiresAt: week}, {Name: x}}}), authority.ErrGrantExceedsAuthority},
		{"an expired grant listed again is a new grant", aMgr.MayChangeOverrides(expired, authority.Overrides{Granted: grants(x)}), authority.ErrGrantExceedsAuthority},
		{"a grant expiring exactly now is expired", aMgr.MayChangeOverrides(boundary, authority.Overrides{Granted: grants(x)}), authority.ErrGrantExceedsAuthority},
		{"a grant expiring exactly now is not carried over as live", aMgr.MayChangeOverrides(boundary, authority.Overrides{Granted: []authority.Override{{Name: x, ExpiresAt: t0}}}), authority.ErrGrantExceedsAuthority},
		{"an expired grant needs no ceiling to leave out", aMgr.MayChangeOverrides(expired, authority.Overrides{}), nil},
		{"a permanent grant sent back unchanged", aMgr.MayChangeOverrides(permanentX, authority.Overrides{Granted: grants(x)}), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
	snap := timed.Overrides()
	if len(snap.Granted) != 1 || snap.Granted[0].Name != x || !snap.Granted[0].ExpiresAt.Equal(week) {
		t.Errorf("snapshot of a time-bound grant: %+v", snap)
	}
	if got := expired.Overrides(); len(got.Granted) != 0 {
		t.Errorf("snapshot kept an expired grant: %+v", got)
	}
	snap.Granted[0].Name = "mutated"
	if timed.Overrides().Granted[0].Name != x {
		t.Error("Overrides() returned the member's own slice")
	}
}

// TestPersonState: the zero value cannot act; the constructor is the only way
// to say a person can.
func TestPersonState(t *testing.T) {
	t.Parallel()
	now := t0
	cases := []struct {
		name         string
		active, susp bool
		want         bool
	}{
		{"active", true, false, true},
		{"deactivated", false, false, false},
		{"globally suspended", true, true, false},
		{"deactivated and suspended", false, true, false},
	}
	for _, c := range cases {
		if got := authority.NewPersonState(c.active, c.susp).CanAct(); got != c.want {
			t.Errorf("%s: CanAct = %v, want %v", c.name, got, c.want)
		}
	}
	var zero authority.PersonState
	if zero.CanAct() {
		t.Error("zero PersonState can act")
	}
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	m := mkMembership(18, tA, true, "", userR)
	got, err := authority.MemberOf(m, []*role.Role{userR}, now, zero)
	if err != nil || got.IsActive() {
		t.Errorf("unknown person state: active=%v err=%v, want an inactive member", got.IsActive(), err)
	}
}

// TestAdminMustHold_PurchaseAndWallet: the marketplace money names sit in the must-hold set; the
// retired platform names are gone from it.
func TestAdminMustHold_PurchaseAndWallet(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	list := adminMustHoldNames()
	for _, n := range []string{p.Marketplace.Leads.Purchase, p.Marketplace.Wallet.Read} {
		if !list[n] {
			t.Errorf("%s must be in the must-hold list", n)
		}
	}
}

// A name listed more than once with different expiries is a change to that
// name whichever order the entries come in (the matching expiry listed LAST
// must not hide the conflicting one).
func TestOverrides_DuplicateNamesWithDifferentExpiriesAreAChangeInEitherOrder(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x := p.Crm.Leads.Assign
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	aMgr := actorOf(t, mkMember(t, 15, tA, true, "", mgrR), authority.RankManager, p.Crm.Leads.Read)
	week := t0.Add(7 * 24 * time.Hour)
	timed := mkMemberOv(t, 18, tA, []membership.GrantedOverride{{Permission: permission.FromConstant(x), ExpiresAt: week}}, nil, userR)
	perm := mkMemberOv(t, 21, tA, []membership.GrantedOverride{permanent(x)}, nil, userR)
	wk := authority.Override{Name: x, ExpiresAt: week}
	pm := authority.Override{Name: x}
	cases := []decision{
		{"timed before, matching expiry first", aMgr.MayChangeOverrides(timed, authority.Overrides{Granted: []authority.Override{wk, pm}}), authority.ErrGrantExceedsAuthority},
		{"timed before, matching expiry last", aMgr.MayChangeOverrides(timed, authority.Overrides{Granted: []authority.Override{pm, wk}}), authority.ErrGrantExceedsAuthority},
		{"permanent before, matching expiry first", aMgr.MayChangeOverrides(perm, authority.Overrides{Granted: []authority.Override{pm, wk}}), authority.ErrGrantExceedsAuthority},
		{"permanent before, matching expiry last", aMgr.MayChangeOverrides(perm, authority.Overrides{Granted: []authority.Override{wk, pm}}), authority.ErrGrantExceedsAuthority},
		{"identical duplicates are no change", aMgr.MayChangeOverrides(perm, authority.Overrides{Granted: []authority.Override{pm, pm}}), nil},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

// The snapshot a Member hands out is a copy of BOTH lists: mutating what
// Overrides() returned must not change a later decision.
func TestOverrides_ReturnedSlicesAreCopies(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	aMgr := actorOf(t, mkMember(t, 15, tA, true, "", mgrR), authority.RankManager, p.Crm.Leads.Read)
	target := mkMemberOv(t, 18, tA, []membership.GrantedOverride{permanent(p.Crm.Leads.Read)}, []string{p.Crm.Leads.Assign}, userR)

	snap := target.Overrides()
	snap.Revoked[0] = p.Crm.Leads.Read // forge: pretend Assign was never revoked
	snap.Granted[0].Name = p.Crm.Leads.Read
	snap.Revoked = snap.Revoked[:0]
	// Un-revoking Assign (a name the actor does not hold) must still hit the ceiling.
	err := aMgr.MayChangeOverrides(target, authority.Overrides{Granted: grants(p.Crm.Leads.Read)})
	if !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("un-revoke after mutating the returned snapshot: %v, want ErrGrantExceedsAuthority", err)
	}
	if got := target.Overrides(); !slices.Equal(got.Revoked, []string{p.Crm.Leads.Assign}) {
		t.Errorf("Revoked changed through the returned slice: %v", got.Revoked)
	}
}

// A zero decision instant cannot separate live from expired grants, so the
// projection refuses to exist.
func TestMemberOf_ZeroNowIsRefused(t *testing.T) {
	t.Parallel()
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(18)), PersonID: person.ID(uid(518)),
		TenantID: tA, Status: membership.StatusActive, JoinedAt: t0, RoleAssignments: []role.ID{userR.ID()}})
	got, err := authority.MemberOf(m, []*role.Role{userR}, time.Time{}, activePerson())
	if !errors.Is(err, authority.ErrNoAuthority) || got.Valid() {
		t.Fatalf("MemberOf with zero now: valid=%v err=%v, want ErrNoAuthority and an invalid Member", got.Valid(), err)
	}
}

// Hierarchy round 6: conferral needs a durable hold, the Overrides equality that
// makes a no-op a no-op, and the pins for the holder / reporting / time-bound
// rules that earlier rounds left to mutants.

// mkMemberState is mkMember with an explicit person state (locked, suspended).
func mkMemberState(t *testing.T, n int, state authority.PersonState, reportsTo memberid.ID, roles ...*role.Role) authority.Member {
	t.Helper()
	rids := make([]role.ID, 0, len(roles))
	for _, r := range roles {
		rids = append(rids, r.ID())
	}
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(n)), PersonID: person.ID(uid(n + 500)),
		TenantID: tA, Status: membership.StatusActive, JoinedAt: t0, RoleAssignments: rids, ReportsTo: reportsTo})
	out, err := authority.MemberOf(m, roles, t0, state)
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	return out
}

// narrowedManager is an actor whose stored membership holds `granted` (overrides)
// and the permissions of its roles (viaRoles); the token lists `effective`.
func narrowedManager(t *testing.T, n int, rank authority.Rank, roles []*role.Role, granted []membership.GrantedOverride, viaRoles []string, effective ...string) authority.Actor {
	t.Helper()
	fresh := mkMemberOv(t, n, tA, granted, nil, roles...)
	token := mkActor(t, authority.ActorInput{MembershipID: fresh.ID(), TenantID: tA, Rank: rk(rank), EffectivePermissions: effective})
	a := token.NarrowedBy(fresh, effective, viaRoles)
	if !a.Valid() {
		t.Fatal("narrowed actor invalid")
	}
	return a
}

func timedGrant(name string, at time.Time) membership.GrantedOverride {
	return membership.GrantedOverride{Permission: permission.FromConstant(name), ExpiresAt: at}
}

// TestConferral_NeedsADurableHold: an actor who holds a name only through a
// time-bound grant cannot hand it to anyone, by any route; a durable holder can;
// and removing a name is not conferring it.
func TestConferral_NeedsADurableHold(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x := p.Crm.Leads.Assign
	soon := t0.Add(24 * time.Hour)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Roles.Update)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	carrier := mkRole(40, tA, "Carries X", false, 45, false, x)
	custom := mkRole(41, tA, "Custom", false, 40, false)
	customHasX := mkRole(42, tA, "Custom with X", false, 40, false, x)
	target := mkMember(t, 18, tA, true, "", userR)
	holder := mkMember(t, 19, tA, true, "", custom)
	timedOnly := narrowedManager(t, 15, authority.RankManager, []*role.Role{mgrR}, []membership.GrantedOverride{timedGrant(x, soon)}, []string{p.Roles.Update}, p.Roles.Update, x)
	durable := narrowedManager(t, 16, authority.RankManager, []*role.Role{mgrR}, []membership.GrantedOverride{permanent(x)}, []string{p.Roles.Update}, p.Roles.Update, x)
	viaRole := narrowedManager(t, 17, authority.RankManager, []*role.Role{mgrR}, []membership.GrantedOverride{timedGrant(x, soon)}, []string{p.Roles.Update, x}, p.Roles.Update, x)

	grantX := authority.Overrides{Granted: []authority.Override{{Name: x}}}
	hasTimedX := mkMemberOv(t, 23, tA, []membership.GrantedOverride{timedGrant(x, soon)}, nil, userR)
	hasPermanentX := mkMemberOv(t, 21, tA, []membership.GrantedOverride{permanent(x)}, nil, userR)
	carrierHolder := mkMember(t, 22, tA, true, "", userR, carrier)
	// an INACTIVE role carrying X, still held (ADR 0073): reactivating it gives X back to its holders
	inactiveCarrier := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(uid(43)), TenantID: tA, Name: "Inactive carries X", HierarchyLevel: 45,
		Permissions: []*permission.Permission{permission.FromConstant(x)}, CreatedAt: t0})
	cases := []decision{
		// the overrides route
		{"timed holder grants X by overrides", timedOnly.MayChangeOverrides(target, grantX), authority.ErrGrantExceedsAuthority},
		{"timed holder grants X with an expiry by overrides", timedOnly.MayChangeOverrides(target, authority.Overrides{Granted: []authority.Override{{Name: x, ExpiresAt: soon}}}), authority.ErrGrantExceedsAuthority},
		{"durable holder grants X by overrides", durable.MayChangeOverrides(target, grantX), nil},
		{"holder through a role grants X by overrides", viaRole.MayChangeOverrides(target, grantX), nil},
		// a role assignment of a role carrying X
		{"timed holder assigns a role carrying X", timedOnly.MayAssignRole(target, carrier), authority.ErrGrantExceedsAuthority},
		{"durable holder assigns a role carrying X", durable.MayAssignRole(target, carrier), nil},
		// the role's permission set
		{"timed holder grants X to a role", timedOnly.MayGrantRolePermission(custom, x, hs(holder)), authority.ErrGrantExceedsAuthority},
		{"durable holder grants X to a role", durable.MayGrantRolePermission(custom, x, hs(holder)), nil},
		{"timed holder grants a name the role already carries (nothing conferred)", timedOnly.MayGrantRolePermission(customHasX, x, hs(holder)), nil},
		{"timed holder replaces a role's set with X added", timedOnly.MayReplaceRolePermissions(custom, []string{x}, hs(holder)), authority.ErrGrantExceedsAuthority},
		{"durable holder replaces a role's set with X added", durable.MayReplaceRolePermissions(custom, []string{x}, hs(holder)), nil},
		{"timed holder replaces a set that already carries X, keeping it", timedOnly.MayReplaceRolePermissions(customHasX, []string{x}, hs(holder)), nil},
		{"timed holder creates a role carrying X", timedOnly.MayCreateRole(tA, 45, []string{x}, nil), authority.ErrGrantExceedsAuthority},
		{"durable holder creates a role carrying X", durable.MayCreateRole(tA, 45, []string{x}, nil), nil},
		// reactivating a role gives its permissions back to its holders: a conferral
		{"timed holder reactivates an inactive role carrying X", timedOnly.MayReactivateRole(inactiveCarrier, hs(holder)), authority.ErrGrantExceedsAuthority},
		{"durable holder reactivates an inactive role carrying X", durable.MayReactivateRole(inactiveCarrier, hs(holder)), nil},
		// removing is not conferring
		{"timed holder deactivates a role carrying X", timedOnly.MayDeactivateRole(carrier, hs(holder)), nil},
		{"timed holder revokes X from a role", timedOnly.MayRevokeRolePermission(customHasX, x, hs(holder)), nil},
		{"timed holder removes X by overrides", timedOnly.MayChangeOverrides(hasPermanentX, authority.Overrides{}), nil},
		{"timed holder revokes a role carrying X", timedOnly.MayRevokeRole(carrierHolder, carrier, nil), nil},
		// extending or making permanent a grant the target already has is conferring; shortening is not
		{"timed holder extends a timed grant", timedOnly.MayChangeOverrides(hasTimedX, authority.Overrides{Granted: []authority.Override{{Name: x, ExpiresAt: soon.Add(time.Hour)}}}), authority.ErrGrantExceedsAuthority},
		{"timed holder makes a timed grant permanent", timedOnly.MayChangeOverrides(hasTimedX, grantX), authority.ErrGrantExceedsAuthority},
		{"timed holder shortens a timed grant", timedOnly.MayChangeOverrides(hasTimedX, authority.Overrides{Granted: []authority.Override{{Name: x, ExpiresAt: soon.Add(-time.Hour)}}}), nil},
	}
	// lifting a revoke confers the name back
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false)
	adminTimed := narrowedManager(t, 14, authority.RankAdmin, []*role.Role{adminR}, []membership.GrantedOverride{timedGrant(x, soon)}, nil, x)
	revokedX := mkMemberOv(t, 24, tA, nil, []string{x}, userR)
	cases = append(cases, decision{"timed holder lifts a revoke of X", adminTimed.MayChangeOverrides(revokedX, authority.Overrides{}), authority.ErrGrantExceedsAuthority})
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

func TestOverrides_Equal(t *testing.T) {
	t.Parallel()
	soon := t0.Add(time.Hour)
	g := func(name string, at time.Time) authority.Override {
		return authority.Override{Name: name, ExpiresAt: at}
	}
	a := authority.Overrides{Granted: []authority.Override{g("a", time.Time{}), g("b", soon)}, Revoked: []string{"x", "y"}}
	for name, c := range map[string]struct {
		other authority.Overrides
		want  bool
	}{
		"same":                    {authority.Overrides{Granted: []authority.Override{g("a", time.Time{}), g("b", soon)}, Revoked: []string{"x", "y"}}, true},
		"same, other order":       {authority.Overrides{Granted: []authority.Override{g("b", soon), g("a", time.Time{})}, Revoked: []string{"y", "x"}}, true},
		"expiry differs":          {authority.Overrides{Granted: []authority.Override{g("a", time.Time{}), g("b", soon.Add(time.Second))}, Revoked: []string{"x", "y"}}, false},
		"permanent vs timed":      {authority.Overrides{Granted: []authority.Override{g("a", soon), g("b", soon)}, Revoked: []string{"x", "y"}}, false},
		"a granted name missing":  {authority.Overrides{Granted: []authority.Override{g("a", time.Time{})}, Revoked: []string{"x", "y"}}, false},
		"a granted name replaced": {authority.Overrides{Granted: []authority.Override{g("a", time.Time{}), g("c", soon)}, Revoked: []string{"x", "y"}}, false},
		"a revoked name missing":  {authority.Overrides{Granted: []authority.Override{g("a", time.Time{}), g("b", soon)}, Revoked: []string{"x"}}, false},
		"a revoked name replaced": {authority.Overrides{Granted: []authority.Override{g("a", time.Time{}), g("b", soon)}, Revoked: []string{"x", "z"}}, false},
	} {
		if got := a.Equal(c.other); got != c.want {
			t.Errorf("%s: Equal = %v, want %v", name, got, c.want)
		}
	}
	if !(authority.Overrides{}).Equal(authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}}) {
		t.Error("nil and empty must be equal")
	}
}

// TestTimeBoundHoldings_Pins: a permanent tenant.admin override is never capped;
// a name held by a direct timed grant AND by a timed tenant.admin uses the LATER date.
func TestTimeBoundHoldings_Pins(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	x := p.Tasks.WorkItems.Reassign
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Roles.Approve)
	req := mkMember(t, 18, tA, true, "", mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false))
	soon, mid, later := t0.Add(24*time.Hour), t0.Add(48*time.Hour), t0.Add(90*24*time.Hour)
	ta := p.Meta.TenantAdmin

	permanentAdmin := narrowedManager(t, 15, authority.RankManager, []*role.Role{mgrR}, []membership.GrantedOverride{timedGrant(x, soon), permanent(ta)}, []string{p.Roles.Approve}, p.Roles.Approve, x, ta)
	if got := permanentAdmin.CapApprovalExpiry(req, x, later); !got.Equal(later) {
		t.Errorf("a name also held through a permanent tenant.admin override was capped to %v", got)
	}
	both := narrowedManager(t, 16, authority.RankManager, []*role.Role{mgrR}, []membership.GrantedOverride{timedGrant(x, soon), timedGrant(ta, mid)}, []string{p.Roles.Approve}, p.Roles.Approve, x, ta)
	if got := both.CapApprovalExpiry(req, x, later); !got.Equal(mid) {
		t.Errorf("a name held by a grant until %v and a tenant.admin until %v was capped to %v, want the later one", soon, mid, got)
	}
	bothReversed := narrowedManager(t, 17, authority.RankManager, []*role.Role{mgrR}, []membership.GrantedOverride{timedGrant(x, mid), timedGrant(ta, soon)}, []string{p.Roles.Approve}, p.Roles.Approve, x, ta)
	if got := bothReversed.CapApprovalExpiry(req, x, later); !got.Equal(mid) {
		t.Errorf("the direct grant is the later one: capped to %v, want %v", got, mid)
	}
}

// TestHolderRules_SuspendedHoldersStillHoldTheRole: a holder whose person
// is suspended keeps their roles, so a role edit still acts on them and
// the reporting rule still counts them.
func TestHolderRules_SuspendedHoldersStillHoldTheRole(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Crm.Leads.Read)
	c := mkRole(30, tA, "Shared custom", false, 30, false, p.Crm.Leads.Read)
	execRole := mkRole(31, tA, "Exec2", false, 50, false)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	mgr := actorOf(t, mkMember(t, 15, tA, true, "", mgrR), authority.RankManager, p.Crm.Leads.Read)
	admin := actorOf(t, mkMember(t, 13, tA, true, "", adminR), authority.RankAdmin, adminEffective()...)
	for name, st := range map[string]authority.PersonState{"suspended": suspendedPerson()} {
		peer := mkMemberState(t, 16, st, "", mgrR, c)
		if peer.IsActive() {
			t.Fatalf("%s peer must not count as able to act", name)
		}
		if err := mgr.MayGrantRolePermission(c, p.Crm.Leads.Read, hs(peer)); err == nil {
			t.Errorf("a %s peer manager holds the role: a manager edited it", name)
		}
		boss := mkMember(t, 40, tA, true, "", mgrR)
		holder := mkMemberState(t, 42, st, boss.ID(), execRole)
		if err := admin.MayEditRole(execRole, 20, authority.RoleHolders{Holders: []authority.Member{holder}, Linked: []authority.Member{boss}}); err == nil {
			t.Errorf("a %s holder's reporting line was not checked on a re-level", name)
		}
	}
}

// TestReLevel_TheHoldersOtherLiveRoleDecidesTheirRank: after a re-level a holder's
// rank is the most senior of the new level and their OTHER LIVE roles; a deleted
// role never counts.
func TestReLevel_TheHoldersOtherLiveRoleDecidesTheirRank(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	admin := actorOf(t, mkMember(t, 13, tA, true, "", adminR), authority.RankAdmin, adminEffective()...)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	execRole := mkRole(31, tA, "Exec2", false, 50, false)
	other := mkRole(32, tA, "Other", false, 25, false)
	deleted := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(uid(33)), TenantID: tA, Name: "Gone", HierarchyLevel: 5, CreatedAt: t0})
	mgr := mkMember(t, 40, tA, true, "", mgrR)
	withOther := mkMember(t, 44, tA, true, mgr.ID(), execRole, other)     // rank 25 under a rank-20 manager
	withDeleted := mkMember(t, 45, tA, true, mgr.ID(), execRole, deleted) // rank 50: the deleted role does not count
	h := func(m authority.Member) authority.RoleHolders {
		return authority.RoleHolders{Holders: []authority.Member{m}, Linked: []authority.Member{mgr}}
	}
	cases := []decision{
		{"moving the role senior to the manager breaks a line the other role kept ordered", admin.MayEditRole(execRole, 15, h(withOther)), authority.ErrRoleLevelBreaksReporting},
		{"moving the role junior leaves the other role deciding (25 under 20)", admin.MayEditRole(execRole, 90, h(withOther)), nil},
		{"moving the role to 21 leaves the other role deciding, still junior to the manager", admin.MayEditRole(execRole, 21, h(withOther)), nil},
		{"a deleted role never decides the rank", admin.MayEditRole(execRole, 40, h(withDeleted)), nil},
		{"the same move breaks the line when no role intervenes", admin.MayEditRole(execRole, 20, h(withDeleted)), authority.ErrRoleLevelBreaksReporting},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}

var eqT = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func ov(g []authority.Override, r ...string) authority.Overrides {
	return authority.Overrides{Granted: g, Revoked: r}
}

// Version is the precondition of a replace-overrides save: two override states
// have the same version exactly when they are the same set (Equal), so a save
// made from a read that no longer matches the stored state is told so instead
// of being applied.
func TestOverridesVersion_SameSetSameVersion_AnyChangeADifferentOne(t *testing.T) {
	t.Parallel()
	a, b := authority.Override{Name: "a"}, authority.Override{Name: "b"}
	for _, tc := range []struct {
		name string
		x, y authority.Overrides
		same bool
	}{
		{"identical, any order", ov([]authority.Override{a, b}, "r", "s"), ov([]authority.Override{b, a}, "s", "r"), true},
		{"nil and empty lists", ov(nil), authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}}, true},
		{"a name listed twice is one name", ov([]authority.Override{a, a}, "r", "r"), ov([]authority.Override{a}, "r"), true},
		{"same expiry, different location", ov([]authority.Override{{Name: "a", ExpiresAt: eqT}}), ov([]authority.Override{{Name: "a", ExpiresAt: eqT.In(time.FixedZone("x", 3600))}}), true},
		{"a grant added", ov([]authority.Override{a}), ov([]authority.Override{a, b}), false},
		{"a grant removed (the expiry case: a live grant that is no longer live)", ov([]authority.Override{a, {Name: "b", ExpiresAt: eqT}}), ov([]authority.Override{a}), false},
		{"an expiry changed", ov([]authority.Override{{Name: "a", ExpiresAt: eqT}}), ov([]authority.Override{{Name: "a", ExpiresAt: eqT.Add(time.Second)}}), false},
		{"timed against permanent", ov([]authority.Override{{Name: "a", ExpiresAt: eqT}}), ov([]authority.Override{a}), false},
		{"no expiry reads as permanent, the epoch included", ov([]authority.Override{{Name: "a", ExpiresAt: time.Unix(0, 0)}}), ov([]authority.Override{a}), false},
		{"a revocation added", ov([]authority.Override{a}), ov([]authority.Override{a}, "r"), false},
		{"a revocation removed", ov(nil, "r", "s"), ov(nil, "r"), false},
		{"granted against revoked", ov([]authority.Override{a}), ov(nil, "a"), false},
		{"a name that moved between the lists", ov([]authority.Override{a}, "b"), ov([]authority.Override{b}, "a"), false},
		{"names are not concatenated", ov(nil, "ab", "c"), ov(nil, "a", "bc"), false},
		{"a name cannot imitate two entries", ov(nil, "a\nb"), ov(nil, "a", "b"), false},
		{"a name cannot imitate an expiry", ov([]authority.Override{{Name: "a@permanent"}}), ov([]authority.Override{a}), false},
		{"a revoked name cannot carry the entry separator", ov(nil, "a\nb", "c"), ov(nil, "a", "b\nc"), false},
		{"a granted name cannot carry the entry separator", ov([]authority.Override{{Name: "a@permanent\nb"}, {Name: "c"}}), ov([]authority.Override{a, {Name: "b@permanent\nc"}}), false},
		{"a revoked name cannot imitate a grant", ov(nil, "a@permanent"), ov([]authority.Override{a}), false},
		{"the same name granted and revoked is not the name granted twice", ov([]authority.Override{a}, "a"), ov([]authority.Override{a}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			vx, vy := tc.x.Version(), tc.y.Version()
			if vx == "" || vy == "" {
				t.Fatalf("versions = %q, %q, want never empty (an empty version must never match)", vx, vy)
			}
			if (vx == vy) != tc.same {
				t.Errorf("versions %q and %q: same = %v, want %v", vx, vy, vx == vy, tc.same)
			}
			if got := tc.x.Equal(tc.y); got != tc.same {
				t.Errorf("Equal = %v but the versions say %v: the two must agree", got, tc.same)
			}
		})
	}
}

// The version says nothing about what the overrides are: it is a fixed-length
// token, the same length for an empty set and for a large one.
func TestOverridesVersion_IsOpaqueAndStable(t *testing.T) {
	t.Parallel()
	empty := ov(nil).Version()
	big := ov([]authority.Override{{Name: "crm.leads.read"}, {Name: "crm.leads.assign", ExpiresAt: eqT}}, "identity.roles.view").Version()
	if len(empty) != len(big) {
		t.Errorf("version lengths %d and %d differ: the token must not grow with the set", len(empty), len(big))
	}
	for _, name := range []string{"crm.leads.read", "crm.leads.assign", "identity.roles.view"} {
		if strings.Contains(big, name) {
			t.Errorf("version %q contains the permission name %s", big, name)
		}
	}
	if again := ov([]authority.Override{{Name: "crm.leads.assign", ExpiresAt: eqT}, {Name: "crm.leads.read"}}, "identity.roles.view").Version(); again != big {
		t.Errorf("the same state gave %q then %q", big, again)
	}
}
