package authority_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// ADR 0078: who may change a member's sign-in (email, password) or decide their
// email-change request.
func TestMayManageCredentials_DecisionTable(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Users.Update)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	superR := mkRole(7, tA, "SuperAdmin", true, 0, true)
	userRB := mkRole(25, tB, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)

	owner1 := mkMember(t, 11, tA, true, "", ownerR)
	owner2 := mkMember(t, 12, tA, true, "", ownerR)
	admin := mkMember(t, 13, tA, true, "", adminR)
	admin2 := mkMember(t, 14, tA, true, "", adminR)
	mgr := mkMember(t, 15, tA, true, "", mgrR)
	user := mkMember(t, 18, tA, true, "", userR)
	superMember := mkMember(t, 23, tA, true, "", superR)
	foreign := mkMember(t, 22, tB, true, "", userRB)

	aOwner := mkActor(t, authority.ActorInput{MembershipID: owner1.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})
	aAdmin := mkActor(t, authority.ActorInput{MembershipID: admin.ID(), TenantID: tA, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	aMgr := mkActor(t, authority.ActorInput{MembershipID: mgr.ID(), TenantID: tA, Rank: rk(authority.RankManager), EffectivePermissions: []string{p.Users.Update}})
	aSenior := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(16)), TenantID: tA, Rank: rk(15), EffectivePermissions: []string{p.Users.Update}})
	aNoPerm := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(17)), TenantID: tA, Rank: rk(authority.RankAdmin)})
	// The platform tenant is no company for its own staff (ACR-M8).
	staffUserR := mkRole(35, tP, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	staffColleague := mkMember(t, 38, tP, true, "", staffUserR)
	aStaffAdmin := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(37)), TenantID: tP, PlatformTenantID: tP, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	aUser := mkActor(t, authority.ActorInput{MembershipID: user.ID(), TenantID: tA, Rank: rk(authority.RankUser)})
	aSuper := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(90)), TenantID: tP, Rank: rk(authority.RankOwner), IsSuperUser: true})
	aOp := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	aImp := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(93)), TenantID: tA, Rank: rk(authority.RankOwner), IsImpersonation: true, EffectivePermissions: adminEffective()})
	var zero authority.Actor

	cases := []struct {
		name string
		got  error
		want error
	}{
		{"zero actor", zero.MayManageCredentials(user), authority.ErrNoAuthority},
		{"owner on admin", aOwner.MayManageCredentials(admin), nil},
		{"owner on user", aOwner.MayManageCredentials(user), nil},
		{"admin on manager", aAdmin.MayManageCredentials(mgr), nil},
		// ACR-C1: below the Administrator tier the member-management permission is no credential
		// authority, however it was granted (a role, an override).
		{"manager holding users.update on user", aMgr.MayManageCredentials(user), authority.ErrAdminTierOnly},
		{"senior manager (15) holding users.update on user", aSenior.MayManageCredentials(user), authority.ErrAdminTierOnly},
		{"admin without users.update", aNoPerm.MayManageCredentials(user), authority.ErrNoAuthority},
		{"staff admin on a staff colleague via the company route", aStaffAdmin.MayManageCredentials(staffColleague), authority.ErrInsufficientRank},
		{"admin on admin (lateral)", aAdmin.MayManageCredentials(admin2), authority.ErrInsufficientRank},
		{"user without users.update", aUser.MayManageCredentials(mgr), authority.ErrNoAuthority},
		{"manager on admin (upward): the tier refuses first", aMgr.MayManageCredentials(admin), authority.ErrAdminTierOnly},
		{"self", aAdmin.MayManageCredentials(admin), authority.ErrSelfTarget},
		{"owner on another owner: staff only", aOwner.MayManageCredentials(owner2), authority.ErrCredentialsStaffOnly},
		{"admin on owner: staff only", aAdmin.MayManageCredentials(owner1), authority.ErrCredentialsStaffOnly},
		{"owner on super-admin member: staff only", aOwner.MayManageCredentials(superMember), authority.ErrCredentialsStaffOnly},
		{"cross tenant", aAdmin.MayManageCredentials(foreign), authority.ErrNoAuthority},
		{"operator: no exemption here", aOp.MayManageCredentials(user), authority.ErrNoAuthority},
		{"super user: no exemption here", aSuper.MayManageCredentials(user), authority.ErrNoAuthority},
		{"impersonation", aImp.MayManageCredentials(user), authority.ErrImpersonationNotAllowed},
	}
	for _, c := range cases {
		if !errors.Is(c.got, c.want) || (c.want == nil && c.got != nil) {
			t.Errorf("%s: got %v, want %v", c.name, c.got, c.want)
		}
	}
	if !authority.StaffDecidesCredentials(owner1) || !authority.StaffDecidesCredentials(superMember) || authority.StaffDecidesCredentials(admin) {
		t.Error("StaffDecidesCredentials: owner and super-admin members only")
	}

	// ACR-M1: the target-free half, asked before anything about the target is read.
	pre := []struct {
		name string
		got  error
		want error
	}{
		{"admin in own company", aAdmin.MayManageCredentialsIn(tA), nil},
		{"admin in another company", aAdmin.MayManageCredentialsIn(tB), authority.ErrNoAuthority},
		{"manager holding users.update", aMgr.MayManageCredentialsIn(tA), authority.ErrAdminTierOnly},
		{"user", aUser.MayManageCredentialsIn(tA), authority.ErrNoAuthority},
		{"impersonation", aImp.MayManageCredentialsIn(tA), authority.ErrImpersonationNotAllowed},
		{"operator", aOp.MayManageCredentialsIn(tA), authority.ErrNoAuthority},
		{"zero", zero.MayManageCredentialsIn(tA), authority.ErrNoAuthority},
	}
	for _, c := range pre {
		if !errors.Is(c.got, c.want) || (c.want == nil && c.got != nil) {
			t.Errorf("MayManageCredentialsIn %s: got %v, want %v", c.name, c.got, c.want)
		}
	}
}

// ACR-M7: the person behind the call is canonical, and the staff rule fails closed without one.
func TestActor_OperatorPersonIDIsCanonical(t *testing.T) {
	t.Parallel()
	upper := "0190F1E2-0000-7000-8000-0000000007AA"
	a := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(91)), TenantID: tP, IsPlatformOperator: true, OperatorPersonID: person.ID(upper),
		EffectivePermissions: []string{permission.IdentityPermissions.Platform.UsersManage}})
	if got := a.OperatorPersonID().String(); got != "0190f1e2-0000-7000-8000-0000000007aa" {
		t.Errorf("OperatorPersonID = %q, want the canonical lower-case form", got)
	}
	junk := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(91)), TenantID: tP, IsPlatformOperator: true, OperatorPersonID: "not-a-uuid",
		EffectivePermissions: []string{permission.IdentityPermissions.Platform.UsersManage}})
	if junk.OperatorPersonID() != "" || !errors.Is(junk.MayManageCredentialsAsStaff(person.ID(uid(700)), false), authority.ErrNoAuthority) {
		t.Errorf("a non-uuid person id names no person: %q", junk.OperatorPersonID())
	}
	noPerson := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(91)), TenantID: tP, IsPlatformOperator: true,
		EffectivePermissions: []string{permission.IdentityPermissions.Platform.UsersManage}})
	if err := noPerson.MayManageCredentialsAsStaff(person.ID(uid(700)), false); !errors.Is(err, authority.ErrNoAuthority) {
		t.Errorf("staff without a person: got %v, want ErrNoAuthority", err)
	}
	if !a.MayDecideEmailChangesAsStaff() || noPerson.MayDecideEmailChangesAsStaff() {
		t.Error("MayDecideEmailChangesAsStaff: an operator with a person (and platform.users.manage) only")
	}
}

func TestMayManageCredentialsAsStaff_DecisionTable(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	target := person.ID(uid(700))
	opPerson := person.ID(uid(701))
	aOp := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true,
		EffectivePermissions: []string{p.Platform.UsersManage}, OperatorPersonID: opPerson})
	aSuper := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(90)), TenantID: tP, Rank: rk(authority.RankOwner), IsSuperUser: true, OperatorPersonID: person.ID(uid(702))})
	aImp := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(93)), TenantID: tA, Rank: rk(authority.RankOwner), IsImpersonation: true,
		EffectivePermissions: adminEffective(), OperatorPersonID: person.ID(uid(703))})
	aAdmin := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(13)), TenantID: tA, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	var zero authority.Actor

	cases := []struct {
		name string
		got  error
		want error
	}{
		{"zero actor", zero.MayManageCredentialsAsStaff(target, false), authority.ErrNoAuthority},
		{"zero target", aOp.MayManageCredentialsAsStaff("", false), authority.ErrNoAuthority},
		{"operator on a company member", aOp.MayManageCredentialsAsStaff(target, false), nil},
		{"operator on staff", aOp.MayManageCredentialsAsStaff(target, true), authority.ErrInsufficientRank},
		{"operator on their own person", aOp.MayManageCredentialsAsStaff(opPerson, false), authority.ErrSelfTarget},
		{"super user on staff", aSuper.MayManageCredentialsAsStaff(target, true), nil},
		{"impersonation", aImp.MayManageCredentialsAsStaff(target, false), authority.ErrImpersonationNotAllowed},
		{"company admin", aAdmin.MayManageCredentialsAsStaff(target, false), authority.ErrNoAuthority},
	}
	for _, c := range cases {
		if !errors.Is(c.got, c.want) || (c.want == nil && c.got != nil) {
			t.Errorf("%s: got %v, want %v", c.name, c.got, c.want)
		}
	}
}
