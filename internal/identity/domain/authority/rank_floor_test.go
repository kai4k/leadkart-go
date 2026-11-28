package authority_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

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
	mgrID := membership.ID(uid(15))
	mgr := actorOf(t, mkMember(t, 15, tA, true, "", mgrR), authority.RankManager, p.Roles.Approve)
	last := actorOf(t, mkMember(t, 17, tA, true, "", lastR), authority.RankNone, p.Roles.Approve)
	super := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(90)), TenantID: tP, IsSuperUser: true})
	op := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(91)), TenantID: tP, Rank: rk(authority.RankNone), IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	opHome := mkActor(t, authority.ActorInput{MembershipID: membership.ID(uid(92)), TenantID: tA, Rank: rk(authority.RankManager), IsPlatformOperator: true, EffectivePermissions: []string{p.Roles.Approve}})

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
		tenantArg tenant.ID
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
