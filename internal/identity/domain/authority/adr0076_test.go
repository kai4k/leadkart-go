package authority_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// ADR 0076 L8 (amends ADR 0069 D3): replacing or clearing the manager of a member whose current
// manager has left needs no authority over that manager. A departed manager has no claim on the
// link. The actor still needs authority over the member and an eligible new manager.
func TestADR0076_InactiveManagerNeedsNoAuthorityToReplace(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	mgrR := mkRole(3, tA, role.SystemRoles.Tenant.SalesManager, false, 20, false, p.Roles.Approve)
	tlR := mkRole(4, tA, role.SystemRoles.Tenant.TeamLead, false, 30, false, p.Roles.Approve)
	userR := mkRole(5, tA, role.SystemRoles.Tenant.SalesExecutive, false, 50, false)

	inactiveMgr := mkMember(t, 21, tA, false, "", mgrR)
	activeMgr := mkMember(t, 15, tA, true, "", mgrR)
	tl := mkMember(t, 17, tA, true, "", tlR)
	tl2 := mkMember(t, 25, tA, true, inactiveMgr.ID(), tlR)
	orphan := mkMember(t, 24, tA, true, inactiveMgr.ID(), userR) // a report of the leaver
	ofActive := mkMember(t, 26, tA, true, activeMgr.ID(), userR) // a report of a manager still here
	aTL := mkActor(t, authority.ActorInput{MembershipID: tl.ID(), TenantID: tA, Rank: rk(authority.RankTeamLead), EffectivePermissions: []string{p.Roles.Approve}})

	cases := []struct {
		name string
		got  error
		want error
	}{
		{"replace the leaver's manager link: no authority over the leaver needed", aTL.MayReplaceManager(orphan, tl, &inactiveMgr), nil},
		{"clear it", aTL.MayClearManager(orphan, &inactiveMgr), nil},
		{"control: an active manager of equal rank to the actor still cannot be displaced", aTL.MayReplaceManager(ofActive, tl, &activeMgr), authority.ErrInsufficientRank},
		{"control: the actor still needs authority over the member", aTL.MayReplaceManager(tl2, tl, &inactiveMgr), authority.ErrInsufficientRank},
		{"control: the new manager must still be active", aTL.MayReplaceManager(orphan, inactiveMgr, &inactiveMgr), authority.ErrManagerNotEligible},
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
