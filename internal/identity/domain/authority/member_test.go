package authority_test

import (
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"strings"
	"testing"
)

// ADR 0076 L8 (amends ADR 0069 D3): replacing or clearing the manager of a member whose current
// manager has left needs no authority over that manager. A departed manager has no claim on the
// link. The actor still needs authority over the member and an eligible new manager.
func TestADR0076_LeftManagerNeedsNoAuthorityToReplace(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Roles.Approve)
	tlR := mkRole(4, tA, role.SystemRoles.Tenant.TeamLead, false, 30, false, p.Roles.Approve)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)

	leftMgr := mkMember(t, 21, tA, false, "", mgrR)
	activeMgr := mkMember(t, 15, tA, true, "", mgrR)
	tl := mkMember(t, 17, tA, true, "", tlR)
	tl2 := mkMember(t, 25, tA, true, leftMgr.ID(), tlR)
	orphan := mkMember(t, 24, tA, true, leftMgr.ID(), userR)     // a report of the leaver
	ofActive := mkMember(t, 26, tA, true, activeMgr.ID(), userR) // a report of a manager still here
	aTL := mkActor(t, authority.ActorInput{MembershipID: tl.ID(), TenantID: tA, Rank: rk(authority.RankTeamLead), EffectivePermissions: []string{p.Roles.Approve}})

	cases := []struct {
		name string
		got  error
		want error
	}{
		{"replace the leaver's manager link: no authority over the leaver needed", aTL.MayReplaceManager(orphan, tl, &leftMgr), nil},
		{"clear it", aTL.MayClearManager(orphan, &leftMgr), nil},
		{"control: an active manager of equal rank to the actor still cannot be displaced", aTL.MayReplaceManager(ofActive, tl, &activeMgr), authority.ErrInsufficientRank},
		{"control: the actor still needs authority over the member", aTL.MayReplaceManager(tl2, tl, &leftMgr), authority.ErrInsufficientRank},
		{"control: the new manager must still be active", aTL.MayReplaceManager(orphan, leftMgr, &leftMgr), authority.ErrManagerNotEligible},
	}
	for _, tc := range cases {
		if !errors.Is(tc.got, tc.want) && (tc.want != nil || tc.got != nil) {
			t.Errorf("%s: got %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}

// ADR 0076 W10 (amends ADR 0069 D8): "the requester's manager" is the nearest ACTIVE member above
// the requester. The command loads it; the policy decides with it instead of the stored link.
func TestADR0076_ApprovalGoesToTheEffectiveManager(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Crm.Leads.Read, p.Roles.Approve)
	tlR := mkRole(4, tA, role.SystemRoles.Tenant.TeamLead, false, 30, false, p.Crm.Leads.Read, p.Roles.Approve)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false, p.Crm.Leads.Read)

	mgr := mkMember(t, 15, tA, true, "", mgrR)
	tlGone := mkMember(t, 17, tA, false, mgr.ID(), tlR) // the team lead has left; the manager above still stands
	user := mkMember(t, 18, tA, true, tlGone.ID(), userR)
	aMgr := mkActor(t, authority.ActorInput{MembershipID: mgr.ID(), TenantID: tA, Rank: rk(authority.RankManager), EffectivePermissions: []string{p.Crm.Leads.Read, p.Roles.Approve}})

	if err := aMgr.MayApprove(user, p.Crm.Leads.Read); !errors.Is(err, authority.ErrNotApprover) {
		t.Fatalf("without the effective manager the stored link decides: got %v, want ErrNotApprover", err)
	}
	if got := user.EffectiveManager(); got != tlGone.ID() {
		t.Fatalf("an unset effective manager is the stored link: got %s", got)
	}
	standIn := user.WithEffectiveManager(mgr.ID())
	if got := standIn.EffectiveManager(); got != mgr.ID() {
		t.Fatalf("EffectiveManager = %s, want %s", got, mgr.ID())
	}
	if err := aMgr.MayApprove(standIn, p.Crm.Leads.Read); err != nil {
		t.Errorf("the nearest active manager approves while the team lead is gone: %v", err)
	}
	if err := aMgr.MayDeny(standIn); err != nil {
		t.Errorf("and denies: %v", err)
	}
	// the stored link is untouched: the value type is copied
	if user.EffectiveManager() != tlGone.ID() {
		t.Error("WithEffectiveManager must not change the receiver")
	}
	// someone else's effective manager does not decide for this requester
	other := user.WithEffectiveManager(tlGone.ID())
	if err := aMgr.MayApprove(other, p.Crm.Leads.Read); !errors.Is(err, authority.ErrNotApprover) {
		t.Errorf("not the effective manager: got %v, want ErrNotApprover", err)
	}
}

// mkMemberIn builds a member in the given membership status for the given person state
// (ADR 0079: an Inactive member is still with the company, a Left one is not).
func mkMemberIn(t *testing.T, n int, tid tenancy.ID, status membership.Status, ps authority.PersonState, reportsTo memberid.ID, roles ...*role.Role) authority.Member {
	t.Helper()
	ids := make([]role.ID, 0, len(roles))
	for _, r := range roles {
		ids = append(ids, r.ID())
	}
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(n)), PersonID: person.ID(uid(n + 500)),
		TenantID: tid, Status: status, JoinedAt: t0, RoleAssignments: ids, ReportsTo: reportsTo})
	out, err := authority.MemberOf(m, roles, t0, ps)
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	return out
}

// managerWorld is an admin, a sales executive with no manager, and a sales-manager role.
type managerWorld struct {
	admin authority.Actor
	exec  authority.Member
	mgrR  *role.Role
}

func newManagerWorld(t *testing.T) managerWorld {
	t.Helper()
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, permission.IdentityPermissions.Meta.TenantAdmin)
	execR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	return managerWorld{
		admin: actorOf(t, mkMember(t, 13, tA, true, "", adminR), authority.RankAdmin, adminEffective()...),
		exec:  mkMember(t, 30, tA, true, "", execR),
		mgrR:  mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false),
	}
}

func TestMaySetManager_InactiveManagerAccepted(t *testing.T) {
	t.Parallel()
	w := newManagerWorld(t)
	mgr := mkMemberIn(t, 21, tA, membership.StatusInactive, activePerson(), "", w.mgrR)
	if err := w.admin.MayReplaceManager(w.exec, mgr, nil); err != nil {
		t.Fatalf("a switched-off manager is still with the company: err = %v, want nil", err)
	}
}

func TestMaySetManager_LeftManagerRefused(t *testing.T) {
	t.Parallel()
	w := newManagerWorld(t)
	mgr := mkMemberIn(t, 21, tA, membership.StatusLeft, activePerson(), "", w.mgrR)
	if err := w.admin.MayReplaceManager(w.exec, mgr, nil); !errors.Is(err, authority.ErrManagerNotEligible) {
		t.Fatalf("a manager who has left: err = %v, want ErrManagerNotEligible", err)
	}
}

func TestMaySetManager_SuspendedPersonRefused(t *testing.T) {
	t.Parallel()
	w := newManagerWorld(t)
	for name, mgr := range map[string]authority.Member{
		"active, person suspended":   mkMemberIn(t, 21, tA, membership.StatusActive, suspendedPerson(), "", w.mgrR),
		"inactive, person suspended": mkMemberIn(t, 22, tA, membership.StatusInactive, suspendedPerson(), "", w.mgrR),
	} {
		if err := w.admin.MayReplaceManager(w.exec, mgr, nil); !errors.Is(err, authority.ErrManagerNotEligible) {
			t.Errorf("%s: err = %v, want ErrManagerNotEligible", name, err)
		}
	}
}

// A switched-off manager still has a claim on the link: removing them needs the same authority
// as removing an Active manager (only a manager who has left gives it up, ADR 0076 L8).
func TestMayUnlinkManager_InactiveManagerKeepsTheClaim(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	hrR := mkRole(6, tA, "HR", false, 30, false, p.Users.Update)
	hr := actorOf(t, mkMember(t, 14, tA, true, "", hrR), 30, p.Users.Update)
	execR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false)
	newMgr := mkMember(t, 23, tA, true, "", mkRole(7, tA, "Lead", false, 40, false))
	for name, c := range map[string]struct {
		status membership.Status
		want   error
	}{
		"inactive manager": {membership.StatusInactive, authority.ErrInsufficientRank},
		"left manager":     {membership.StatusLeft, nil},
	} {
		cur := mkMemberIn(t, 21, tA, c.status, activePerson(), "", mgrR)
		sub := mkMember(t, 31, tA, true, cur.ID(), execR)
		if err := hr.MayReplaceManager(sub, newMgr, &cur); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
}

func TestReportingHolds_InactiveManagerStillOrders(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	admin := actorOf(t, mkMember(t, 13, tA, true, "", adminR), authority.RankAdmin, adminEffective()...)
	execRole := mkRole(31, tA, "Exec2", false, 50, false)
	mgr := mkMemberIn(t, 40, tA, membership.StatusInactive, activePerson(), "", mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false))
	holder := mkMember(t, 42, tA, true, mgr.ID(), execRole)
	err := admin.MayEditRole(execRole, 20, authority.RoleHolders{Holders: []authority.Member{holder}, Linked: []authority.Member{mgr}})
	if !errors.Is(err, authority.ErrRoleLevelBreaksReporting) {
		t.Fatalf("re-level under a switched-off manager: err = %v, want ErrRoleLevelBreaksReporting", err)
	}
	// a switched-off holder is still checked against their manager
	activeMgr := mkMember(t, 41, tA, true, "", mkRole(4, tA, "Mgr2", false, 20, false))
	inactiveHolder := mkMemberIn(t, 43, tA, membership.StatusInactive, activePerson(), activeMgr.ID(), execRole)
	err = admin.MayEditRole(execRole, 20, authority.RoleHolders{Holders: []authority.Member{inactiveHolder}, Linked: []authority.Member{activeMgr}})
	if !errors.Is(err, authority.ErrRoleLevelBreaksReporting) {
		t.Fatalf("re-level of a switched-off holder: err = %v, want ErrRoleLevelBreaksReporting", err)
	}
}

func mkMembership(n int, tid tenancy.ID, active bool, reportsTo memberid.ID, roles ...*role.Role) *membership.Membership {
	rids := make([]role.ID, 0, len(roles))
	for _, r := range roles {
		rids = append(rids, r.ID())
	}
	status := membership.StatusActive
	if !active {
		status = membership.StatusLeft
	}
	return membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(n)), PersonID: person.ID(uid(n + 500)),
		TenantID: tid, Status: status, JoinedAt: t0, RoleAssignments: rids, ReportsTo: reportsTo})
}

func TestNewActor_MissingOrOutOfRangeRankIsRankNone(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	owner2 := mkMember(t, 12, tA, true, "", ownerR)
	minus, over, max := -1, 150, 99
	for name, rank := range map[string]*int{"nil": nil, "negative": &minus, "above 99": &over, "99": &max} {
		a := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(15)), TenantID: tA, Rank: rank, EffectivePermissions: adminEffective()})
		if a.Rank() != authority.RankNone {
			t.Errorf("%s: Rank() = %d, want RankNone", name, a.Rank())
		}
		if err := a.MayActOn(owner2); !errors.Is(err, authority.ErrInsufficientRank) {
			t.Errorf("%s: MayActOn(owner) = %v, want insufficient rank", name, err)
		}
	}
	zero := 0
	if a := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(15)), TenantID: tA, Rank: &zero}); a.Rank() != authority.RankOwner {
		t.Errorf("explicit rank 0 = %d, want owner", a.Rank())
	}
}

func TestZeroActorDeniesEveryDecision(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	user := mkMember(t, 18, tA, true, "", userR)
	var zero authority.Actor
	for name, err := range map[string]error{
		"MayActOn":           zero.MayActOn(user),
		"MayChangeOverrides": zero.MayChangeOverrides(user, authority.Overrides{}),
		"MayDeactivate":      zero.MayDeactivate(user, nil),
		"MayDeactivateRole":  zero.MayDeactivateRole(userR, authority.RoleHolders{}),
		"MayReplaceManager":  zero.MayReplaceManager(user, owner, nil),
		"MayClearManager":    zero.MayClearManager(user, nil),
		"MayAssignRole":      zero.MayAssignRole(user, userR),
		"MayRevokeRole":      zero.MayRevokeRole(user, userR, nil),
		"MayCreateRole":      zero.MayCreateRole(tA, 60, nil, nil),
		"MayEditRole":        zero.MayEditRole(userR, authority.NoLevelChange, authority.RoleHolders{}),
		"MaySetRoleParent":   zero.MaySetRoleParent(userR, nil),
		"MayApprove":         zero.MayApprove(user, p.Crm.Leads.Read),
		"MayDeny":            zero.MayDeny(user),
	} {
		if !errors.Is(err, authority.ErrNoAuthority) {
			t.Errorf("zero Actor %s = %v, want no authority", name, err)
		}
	}
	if zero.Valid() || zero.Rank() != authority.RankNone || zero.IsSuperUser() || zero.IsPlatformOperator() || zero.IsImpersonation() {
		t.Error("zero Actor must be invalid, RankNone, with no flags")
	}
}

func TestZeroMemberDeniesEveryDecision(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	user := mkMember(t, 18, tA, true, "", userR)
	report := mkMember(t, 20, tA, true, owner.ID(), userR)
	var zero authority.Member
	actors := map[string]authority.Actor{
		"owner": mkActor(t, authority.ActorInput{MembershipID: owner.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()}),
		"super": mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true}),
		"op": mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, IsPlatformOperator: true,
			EffectivePermissions: []string{p.Platform.UsersManage}}),
	}
	for who, a := range actors {
		for name, err := range map[string]error{
			"MayActOn target":       a.MayActOn(zero),
			"MayAssignRole target":  a.MayAssignRole(zero, userR),
			"MayRevokeRole target":  a.MayRevokeRole(zero, userR, nil),
			"MayChangeOverrides":    a.MayChangeOverrides(zero, authority.Overrides{}),
			"MayDeactivate":         a.MayDeactivate(zero, nil),
			"MayReplaceManager sub": a.MayReplaceManager(zero, owner, nil),
			"MayReplaceManager mgr": a.MayReplaceManager(report, zero, &owner),
			"MayReplaceManager cur": a.MayReplaceManager(report, user, &zero),
			"MayClearManager sub":   a.MayClearManager(zero, nil),
			"MayClearManager cur":   a.MayClearManager(report, &zero),
			"MayApprove requester":  a.MayApprove(zero, p.Crm.Leads.Read),
			"MayDeny requester":     a.MayDeny(zero),
			"GuardLastOwner":        authority.GuardLastOwner(zero, []authority.Member{owner}),
		} {
			if !errors.Is(err, authority.ErrNoAuthority) {
				t.Errorf("%s actor, zero Member, %s = %v, want no authority", who, name, err)
			}
		}
	}
	if zero.Valid() || zero.Rank() != authority.RankNone || zero.IsOwner() || zero.IsActive() || zero.IsSuperAdmin() {
		t.Error("zero Member must be invalid, RankNone, inactive, not owner")
	}
}

func TestMemberOf_RequiresTheFullTenantLocalRoleSet(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	foreignR := mkRole(6, tB, "Foreign", false, 50, false)
	deleted := role.UnmarshalFromDB(role.Snapshot{ID: role.ID(uid(7)), TenantID: tA, Name: "Gone", HierarchyLevel: 1, CreatedAt: t0})
	stray := mkRole(8, tA, "Stray", false, 40, false)

	m := mkMembership(11, tA, true, "", ownerR, userR, deleted)
	got, err := authority.MemberOf(m, []*role.Role{ownerR, userR, deleted}, t0, activePerson())
	if err != nil || got.Rank() != authority.RankOwner || !got.IsOwner() || !got.Valid() {
		t.Fatalf("complete set: (%+v, %v)", got, err)
	}
	for name, roles := range map[string][]*role.Role{
		"nil roles (owner would look weakest)": nil,
		"owner role missing":                   {userR, deleted},
		"deleted role missing":                 {ownerR, userR},
		"unassigned extra role":                {ownerR, userR, deleted, stray},
		"nil entry":                            {ownerR, userR, deleted, nil},
	} {
		if got, err := authority.MemberOf(m, roles, t0, activePerson()); !errors.Is(err, authority.ErrNoAuthority) || got.Valid() {
			t.Errorf("%s: MemberOf = (%+v, %v), want invalid Member and no authority", name, got, err)
		}
	}
	cross := mkMembership(12, tA, true, "", foreignR)
	if _, err := authority.MemberOf(cross, []*role.Role{foreignR}, t0, activePerson()); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("role from another tenant: %v, want no authority", err)
	}
	if _, err := authority.MemberOf(nil, nil, t0, activePerson()); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("nil membership: %v, want no authority", err)
	}
	bad := membership.UnmarshalFromDB(membership.Snapshot{ID: "not-a-uuid", PersonID: person.ID(uid(1)), TenantID: tA, Status: membership.StatusActive, JoinedAt: t0})
	if _, err := authority.MemberOf(bad, nil, t0, activePerson()); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("non-uuid membership id: %v, want no authority", err)
	}
	badTenant := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(13)), PersonID: person.ID(uid(1)), TenantID: "", Status: membership.StatusActive, JoinedAt: t0})
	if _, err := authority.MemberOf(badTenant, nil, t0, activePerson()); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("zero tenant id: %v, want no authority", err)
	}
	badMgr := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(uid(13)), PersonID: person.ID(uid(1)), TenantID: tA, Status: membership.StatusActive, JoinedAt: t0, ReportsTo: "nope"})
	if _, err := authority.MemberOf(badMgr, nil, t0, activePerson()); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("non-uuid manager id: %v, want no authority", err)
	}
	upper := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(strings.ToUpper(uid(13))), PersonID: person.ID(uid(1)),
		TenantID: tenancy.ID(strings.ToUpper(tA.String())), Status: membership.StatusActive, JoinedAt: t0, ReportsTo: memberid.ID(strings.ToUpper(uid(14)))})
	canon, err := authority.MemberOf(upper, nil, t0, activePerson())
	if err != nil || canon.ID() != memberid.ID(uid(13)) || canon.TenantID() != tA || canon.ReportsTo() != memberid.ID(uid(14)) {
		t.Errorf("uppercase ids not canonicalised: %+v, %v", canon, err)
	}
}

func TestCustomLevelZeroRoleHolderIsNotAnOwner(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	rogueR := mkRole(9, tA, "Rogue", false, 0, false)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	rogue := mkMember(t, 19, tA, true, "", rogueR)
	if rogue.IsOwner() || rogue.Rank() != authority.RankUser {
		t.Fatalf("level-0 custom holder: owner=%v rank=%d, want not owner, rank %d (user tier)", rogue.IsOwner(), rogue.Rank(), authority.RankUser)
	}
	ownerActor := mkActor(t, authority.ActorInput{MembershipID: owner.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})
	if err := ownerActor.MayActOn(rogue); err != nil {
		t.Errorf("owner acts on a custom level-0 holder: %v", err)
	}
	rogueActor := mkActor(t, authority.ActorInput{MembershipID: rogue.ID(), TenantID: tA, Rank: rk(authority.RankUser), EffectivePermissions: adminEffective()})
	if err := rogueActor.MayActOn(owner); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Errorf("custom level-0 holder acts on a real owner: %v, want insufficient rank", err)
	}
}

func TestMayCreateRole_TenantAndInitialPermissions(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	admin := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(13)), TenantID: tA, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	super := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	op := mkActor(t, authority.ActorInput{MembershipID: memberid.ID(uid(91)), TenantID: tP, Rank: rk(50), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.RolesManage}})
	cases := map[string]struct {
		got  error
		want error
	}{
		"admin, own tenant":                    {admin.MayCreateRole(tA, 11, []string{p.Crm.Leads.Read}, nil), nil},
		"admin, other tenant":                  {admin.MayCreateRole(tB, 11, nil, nil), authority.ErrNoAuthority},
		"admin, tenant.admin in initial perms": {admin.MayCreateRole(tA, 11, []string{p.Meta.TenantAdmin}, nil), authority.ErrGrantExceedsAuthority},
		"admin, reserved in initial perms":     {admin.MayCreateRole(tA, 11, []string{p.Platform.TenantsManage}, nil), authority.ErrGrantExceedsAuthority},
		"admin, unknown in initial perms":      {admin.MayCreateRole(tA, 11, []string{"nope"}, nil), authority.ErrGrantExceedsAuthority},
		"admin, level above 99":                {admin.MayCreateRole(tA, 100, nil, nil), authority.ErrInsufficientRank},
		"admin, negative level":                {admin.MayCreateRole(tA, -1, nil, nil), authority.ErrInsufficientRank},
		"super, other tenant":                  {super.MayCreateRole(tB, 11, []string{p.Platform.TenantsManage}, nil), nil},
		"exempt operator, other tenant, level 11, tenant.admin in initial perms": {op.MayCreateRole(tB, 11, []string{p.Meta.TenantAdmin}, nil), authority.ErrOwnershipAuthorityRequired},
		"exempt operator, other tenant, level 11":                                {op.MayCreateRole(tB, 11, []string{p.Crm.Leads.Read}, nil), nil},
		"exempt operator, own tenant follows rank":                               {op.MayCreateRole(tP, 11, nil, nil), authority.ErrInsufficientRank},
	}
	for name, c := range cases {
		if c.want == nil && c.got != nil || c.want != nil && !errors.Is(c.got, c.want) {
			t.Errorf("%s: got %v, want %v", name, c.got, c.want)
		}
	}
}
