package authority_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// Owner decision 2026-12-14 (lane OW): a member's mobile names them as the owner of imported customers, so
// it is set by the member themself, for their own, or by the Administrator tier (and platform staff) over
// a member they may act on; a manager who may edit a report's profile may not give them a number.
//
// Round 1 (review I-2): who set it is the actor's tier, never self versus other. An admin-equivalent actor
// (the Administrator tier and above, a super user, an operator in the company, an impersonation session)
// sets an admin-set number, their own included; a member below the tier sets only their own, and it is not
// admin-set.
func TestMaySetMobile_SelfOrTheAdminTier_ProvenanceFromTheTier(t *testing.T) {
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
	aOwner := mkActor(t, authority.ActorInput{MembershipID: owner.ID(), TenantID: tA, Rank: rk(authority.RankOwner), EffectivePermissions: adminEffective()})
	aMgr := mkActor(t, authority.ActorInput{MembershipID: mgr.ID(), TenantID: tA, Rank: rk(authority.RankManager), EffectivePermissions: []string{p.Users.Update}})
	aRep := mkActor(t, authority.ActorInput{MembershipID: rep.ID(), TenantID: tA, Rank: rk(authority.RankUser)})
	aSuper := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	aOp := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	aImp := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(93)), TenantID: tA, IsImpersonation: true, EffectivePermissions: adminEffective()})
	aImpAsRep := mkActor(t, authority.ActorInput{MembershipID: rep.ID(), TenantID: tA, IsImpersonation: true, EffectivePermissions: adminEffective()})
	var zero authority.Actor

	for _, tc := range []struct {
		name        string
		actor       authority.Actor
		target      authority.Member
		wantErr     error
		wantByAdmin bool
	}{
		{"a member for their own", aRep, rep, nil, false},
		{"a manager for their own", aMgr, mgr, nil, false},
		{"the administrator for their own", aAdmin, admin, nil, true},
		{"the owner for their own", aOwner, owner, nil, true},
		{"the administrator for a rep", aAdmin, rep, nil, true},
		{"the administrator for a manager", aAdmin, mgr, nil, true},
		{"a manager for their report", aMgr, rep, authority.ErrAdminTierOnly, false},
		{"a rep for their manager", aRep, mgr, authority.ErrInsufficientRank, false},
		{"the administrator for the owner", aAdmin, owner, authority.ErrInsufficientRank, false},
		{"the administrator for another company's member", aAdmin, foreign, authority.ErrNoAuthority, false},
		{"a super user", aSuper, rep, nil, true},
		{"an operator in the company", aOp, rep, nil, true},
		{"an impersonation session", aImp, rep, nil, true},
		{"an impersonation session as the member", aImpAsRep, rep, nil, true},
		{"the zero actor", zero, rep, authority.ErrNoAuthority, false},
	} {
		byAdmin, err := tc.actor.MaySetMobile(tc.target)
		if tc.wantErr == nil && err != nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.wantErr)
		}
		if byAdmin != tc.wantByAdmin {
			t.Errorf("%s: byAdmin = %v, want %v", tc.name, byAdmin, tc.wantByAdmin)
		}
	}
}
