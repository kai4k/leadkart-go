package authority_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// Owner decision 2026-12-14 (lane OW): a member's mobile names them as the owner of imported customers, so
// it is set by the member themself, for their own, or by the Administrator tier (and platform staff) over
// a member they may act on; a manager who may edit a report's profile may not give them a number.
func TestMaySetMobile_SelfOrTheAdminTier(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	adminR := mkRole(2, tA, role.SystemRoles.Tenant.Administrator, false, 10, false, p.Meta.TenantAdmin)
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Users.Update)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)
	ownerR := mkRole(1, tA, role.SystemRoles.Tenant.CompanyOwner, true, 0, false, p.Meta.TenantAdmin)

	admin := mkMember(t, 13, tA, true, "", adminR)
	owner := mkMember(t, 11, tA, true, "", ownerR)
	mgr := mkMember(t, 15, tA, true, "", mgrR)
	rep := mkMember(t, 18, tA, true, mgr.ID(), userR)
	foreign := mkMember(t, 22, tB, true, "", mkRole(25, tB, role.SystemRoles.Tenant.SalesExecutive, false, 50, false))

	aAdmin := mkActor(t, authority.ActorInput{MembershipID: admin.ID(), TenantID: tA, Rank: rk(authority.RankAdmin), EffectivePermissions: adminEffective()})
	aMgr := mkActor(t, authority.ActorInput{MembershipID: mgr.ID(), TenantID: tA, Rank: rk(authority.RankManager), EffectivePermissions: []string{p.Users.Update}})
	aRep := mkActor(t, authority.ActorInput{MembershipID: rep.ID(), TenantID: tA, Rank: rk(authority.RankUser)})
	aSuper := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	aImp := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(93)), TenantID: tA, IsImpersonation: true, EffectivePermissions: adminEffective()})
	var zero authority.Actor

	cases := []decision{
		{"a member for their own", aRep.MaySetMobile(rep), nil},
		{"a manager for their own", aMgr.MaySetMobile(mgr), nil},
		{"the administrator for a rep", aAdmin.MaySetMobile(rep), nil},
		{"the administrator for a manager", aAdmin.MaySetMobile(mgr), nil},
		{"a manager for their report", aMgr.MaySetMobile(rep), authority.ErrAdminTierOnly},
		{"a rep for their manager", aRep.MaySetMobile(mgr), authority.ErrInsufficientRank},
		{"the administrator for the owner", aAdmin.MaySetMobile(owner), authority.ErrInsufficientRank},
		{"the administrator for another company's member", aAdmin.MaySetMobile(foreign), authority.ErrNoAuthority},
		{"a super user", aSuper.MaySetMobile(rep), nil},
		{"an impersonation session", aImp.MaySetMobile(rep), nil},
		{"the zero actor", zero.MaySetMobile(rep), authority.ErrNoAuthority},
	}
	for _, m := range mismatches(cases) {
		t.Error(m)
	}
}
