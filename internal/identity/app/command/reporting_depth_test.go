package command_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// reportingChain builds n members, each holding its own role one level more junior than the
// previous (so every link is a legal manager link) and each reporting to the one before; the
// first is a root. chain[i] sits at depth i.
func (w *authzWorld) reportingChain(t *testing.T, n int, firstLevel int) []*membership.Membership {
	t.Helper()
	out := make([]*membership.Membership, 0, n)
	var prev membership.ID
	for i := range n {
		r := w.addRole(t, 20000+w.next*100+i, fmt.Sprintf("chain-%d-%d", w.next, i), false, firstLevel+i)
		m := w.memberReporting(t, prev, r)
		out = append(out, m)
		prev = m.ID()
	}
	return out
}

// ADR 0076 W10 (amends ADR 0069 D8): when the requester's manager has left, the nearest active
// member above them decides, in every place the decision is made: approve, deny, the view gate
// and the approver queue. The stored link is never rewritten.
func TestPermissionRequest_TheEffectiveManagerDecidesWhenTheManagerHasLeft(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	w := newPRWorld(t)
	mgr := w.member(t, w.manager)
	tlGone := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.teamLead}), ReportsTo: mgr.ID(), Status: membership.StatusLeft, LeftAt: testNow})
	exec := w.memberReporting(t, tlGone.ID(), w.exec)
	peerMgr := w.member(t, w.manager) // a manager of another team: not above the requester
	mgrActor := actorAs(t, mgr.ID(), authority.RankManager, p.Crm.Leads.Read, p.Roles.Approve)
	peerActor := actorAs(t, peerMgr.ID(), authority.RankManager, p.Crm.Leads.Read, p.Roles.Approve)

	// the queue filter of the real adapter is the closure through inactive members; the fake takes a lookup
	w.reqs.ManagerLookup(func(id membership.ID) membership.ID {
		m, err := w.members.GetByID(t.Context(), awTenant, id)
		for err == nil && !m.ReportsTo().IsZero() {
			up, uerr := w.members.GetByID(t.Context(), awTenant, m.ReportsTo())
			if uerr != nil || up.Status() == membership.StatusActive {
				return m.ReportsTo()
			}
			m = up
		}
		return ""
	})
	denied := w.pending(t, exec, p.Crm.Leads.Read, 0)
	asked := w.pending(t, w.memberReporting(t, tlGone.ID(), w.exec), p.Crm.Leads.Read, 0)

	if err := w.view.Handle(t.Context(), command.AuthorizePermissionRequestViewCommand{TenantID: awTenant, RequestID: denied.ID(), Actor: mgrActor}); err != nil {
		t.Errorf("the effective manager may see the request: %v", err)
	}
	if err := w.view.Handle(t.Context(), command.AuthorizePermissionRequestViewCommand{TenantID: awTenant, RequestID: denied.ID(), Actor: peerActor}); !errors.Is(err, command.ErrPermissionRequestNotFound) {
		t.Errorf("a manager of another team must not: %v, want not found", err)
	}
	queue, err := w.queue.Handle(t.Context(), command.ListDecidablePermissionRequestsQuery{TenantID: awTenant, Actor: mgrActor})
	if err != nil || len(queue.Page.Items) != 2 {
		t.Fatalf("queue of the effective manager = %d items, err %v, want both requests", len(queue.Page.Items), err)
	}
	for _, it := range queue.Page.Items {
		if !it.CanApprove {
			t.Errorf("request %s: can_approve false, want true", it.Request.ID())
		}
	}
	if err := w.approveAs(peerActor, asked); err == nil {
		t.Error("a manager of another team approved the request")
	}
	if err := w.approveAs(mgrActor, asked); err != nil {
		t.Errorf("the effective manager approves: %v", err)
	}
	if err := w.denyAs(mgrActor, denied); err != nil {
		t.Errorf("the effective manager denies: %v", err)
	}
	if got, _ := w.members.GetByID(t.Context(), awTenant, exec.ID()); got.ReportsTo() != tlGone.ID() {
		t.Errorf("the stored manager link was rewritten: %s, want %s", got.ReportsTo(), tlGone.ID())
	}
}

// ADR 0076 H8: the manager command refuses a tree deeper than MaxReportingDepth in total: the
// manager's depth from its root, plus one, plus the height of the subtree under the member
// (before this change only the chain above the manager was bounded, so a deep subtree could be
// attached under a deep chain).
func TestAssignUserManager_RefusesATreeDeeperThanTheCap(t *testing.T) {
	t.Parallel()
	w := newAuthzWorld(t)
	chain := w.reportingChain(t, hierarchy.MaxReportingDepth+1, 1) // depths 0..64
	h := w.handlers().setMgr
	run := func(sub, mgr membership.ID) error {
		return h.Handle(t.Context(), command.AssignUserManagerCommand{TenantID: awTenant, MembershipID: sub, ManagerID: mgr, Actor: superActor(t)})
	}
	member := func(level int) *membership.Membership {
		r := w.addRole(t, 30000+w.next, fmt.Sprintf("leaf-%d", w.next), false, level)
		return w.member(t, r)
	}
	// a lone member (height 0) fits at depth 64 and not at depth 65
	if err := run(member(90).ID(), chain[hierarchy.MaxReportingDepth-1].ID()); err != nil {
		t.Errorf("a member under the member at depth 63 would sit at depth 64: %v", err)
	}
	if err := run(member(91).ID(), chain[hierarchy.MaxReportingDepth].ID()); !errors.Is(err, authority.ErrManagerNotEligible) {
		t.Errorf("a member under the member at depth 64 would sit at depth 65: got %v, want ErrManagerNotEligible", err)
	}
	// a member with three levels under it: manager depth + 1 + 3 must stay within 64
	withSubtree := func(top int) *membership.Membership {
		root := member(top)
		prev := root.ID()
		for i := 1; i <= 3; i++ {
			r := w.addRole(t, 40000+w.next, fmt.Sprintf("sub-%d", w.next), false, top+i)
			prev = w.memberReporting(t, prev, r).ID()
		}
		return root
	}
	if err := run(withSubtree(70).ID(), chain[hierarchy.MaxReportingDepth-4].ID()); err != nil {
		t.Errorf("manager at depth 60 + 1 + a subtree of height 3 = 64 must be allowed: %v", err)
	}
	if err := run(withSubtree(75).ID(), chain[hierarchy.MaxReportingDepth-3].ID()); !errors.Is(err, authority.ErrManagerNotEligible) {
		t.Errorf("manager at depth 61 + 1 + a subtree of height 3 = 65: got %v, want ErrManagerNotEligible", err)
	}
}
