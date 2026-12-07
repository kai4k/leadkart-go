package authority_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// mkMemberIn builds a member in the given membership status for the given person state
// (ADR 0079: an Inactive member is still with the company, a Left one is not).
func mkMemberIn(t *testing.T, n int, tid tenant.ID, status membership.Status, ps authority.PersonState, reportsTo membership.ID, roles ...*role.Role) authority.Member {
	t.Helper()
	ids := make([]role.ID, 0, len(roles))
	for _, r := range roles {
		ids = append(ids, r.ID())
	}
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(uid(n)), PersonID: person.ID(uid(n + 500)),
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
		if err := hr.MayReplaceManager(sub, newMgr, &cur); !errors.Is(err, c.want) && !(c.want == nil && err == nil) {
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
