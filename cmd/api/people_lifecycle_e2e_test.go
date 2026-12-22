//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 section 2.5 as amended by ADR 0077 end to end: a leaver is deactivated at once, never
// blocked (L1), their pending requests are cancelled and their reports move per the plan (a
// report that cannot move stays); the reports of an inactive manager stay decidable by the
// nearest active manager above them (W10, ADR 0069 D8 as amended), including in the real
// approver-queue SQL; and one call still moves what a hand-over left (L8).

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestE2E_LeaverLifecycle_DeactivateNeverBlocksAndOneCallMovesTheReports(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "leaver")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }
	p := permission.IdentityPermissions

	mgr := f.createMember(t, owner, "mgr")
	f.assignRole(t, owner.AccessToken, mgr.membershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	leaver := f.createMember(t, owner, "leaver")
	f.assignRole(t, owner.AccessToken, leaver.membershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	exec1 := f.createMember(t, owner, "exec1")
	f.assignRole(t, owner.AccessToken, exec1.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	exec2 := f.createMember(t, owner, "exec2")
	f.assignRole(t, owner.AccessToken, exec2.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	link := func(sub, manager string) {
		t.Helper()
		if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+sub+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: manager}); r.status != http.StatusOK {
			t.Fatalf("link %s -> %s: %d %s", sub, manager, r.status, r.body)
		}
	}
	link(leaver.membershipID, mgr.membershipID)
	link(exec1.membershipID, leaver.membershipID)
	link(exec2.membershipID, leaver.membershipID)
	mgrTok := f.loginToken(t, mgr.email, mgr.password)
	exec1Tok := f.loginToken(t, exec1.email, exec1.password)

	reportsTo := func(id string) string {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/users/"+id, owner.AccessToken, nil)
		var u ports.UserDto
		if r.status != http.StatusOK || json.Unmarshal(r.body, &u) != nil {
			t.Fatalf("get user %s: %d %s", id, r.status, r.body)
		}
		return u.ReportsTo
	}

	// L1 and ADR 0077: the leaver holds a lead, has reports and has raised a request; deactivation
	// is never blocked and cancels the request. The plan names a receiver for the reports who is
	// no more senior than they are, so each report is skipped and stays under the inactive leaver
	// (the state a failed hand-over leaves). The lead stays with the leaver until the worker moves it.
	lead := f.seedLeadAssignedTo(t, owner.TenantID, leaver.membershipID)
	leaverTok := f.loginToken(t, leaver.email, leaver.password)
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/permission-requests", leaverTok,
		ports.CreatePermissionRequestRequest{Permission: p.Crm.Leads.ReadAll, DurationDays: 7, Reason: elevationReason}); r.status != http.StatusCreated {
		t.Fatalf("the leaver raises a request: %d %s", r.status, r.body)
	}
	// the receiver's role is named, not left to createMember's default (LVR-M18): a Sales Executive is
	// exactly as senior as the reports, so the skip rests on that rule and no other
	peer := f.createMember(t, owner, "peer")
	f.assignRole(t, owner.AccessToken, peer.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	dec := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.membershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{
			Reason:   "left the company",
			Handover: &ports.HandoverRequestDto{ReportsToMembershipID: peer.membershipID},
		})
	var gone ports.UserDto
	if dec.status != http.StatusOK || json.Unmarshal(dec.body, &gone) != nil || gone.Handover == nil {
		t.Fatalf("deactivate a manager who holds leads and reports: %d %s, want 200 (never blocked) with the hand-over", dec.status, dec.body)
	}
	if h := gone.Handover; h.RequestsCancelled != 1 || h.Reports.Moved != 0 || h.Reports.Skipped != 2 {
		t.Errorf("hand-over %+v, want the leaver's request cancelled and both reports skipped", h)
	}
	for _, e := range []createdMember{exec1, exec2} {
		if got := reportsTo(e.membershipID); got != leaver.membershipID {
			t.Errorf("after the deactivation %s reports to %q, want %s (a skipped report stays)", e.membershipID, got, leaver.membershipID)
		}
	}
	if got := reportsTo(leaver.membershipID); got != mgr.membershipID {
		t.Errorf("the leaver's own manager link is %q, want %s", got, mgr.membershipID)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+lead, mgrTok, nil); r.status != http.StatusOK {
		t.Errorf("the manager above the leaver reads the leaver's lead: %d %s, want 200", r.status, r.body)
	}

	// W10: the requester's manager has left, so the nearest active member above decides (queue SQL included)
	sub := f.authedJSON(t, http.MethodPost, "/api/v1/permission-requests", exec1Tok,
		ports.CreatePermissionRequestRequest{Permission: p.Crm.Leads.Assign, Reason: elevationReason})
	var created ports.CreatePermissionRequestResponse
	if sub.status != http.StatusCreated || json.Unmarshal(sub.body, &created) != nil {
		t.Fatalf("submit a permission request: %d %s", sub.status, sub.body)
	}
	q := f.authedJSON(t, http.MethodGet, "/api/v1/permission-requests?role=approver", mgrTok, nil)
	var queue ports.ListPermissionRequestsResponse
	if q.status != http.StatusOK || json.Unmarshal(q.body, &queue) != nil {
		t.Fatalf("approver queue: %d %s", q.status, q.body)
	}
	ids := make([]string, 0, len(queue.Requests))
	for _, r := range queue.Requests {
		ids = append(ids, r.ID)
	}
	if !slices.Contains(ids, created.RequestID) {
		t.Fatalf("the manager above the leaver does not see the report's request in the approver queue: %v", ids)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+created.RequestID+"/approve", mgrTok,
		ports.ApprovePermissionRequestRequest{DecisionReason: "covering for the leaver"}); r.status != http.StatusOK {
		t.Fatalf("the effective manager approves: %d %s, want 200", r.status, r.body)
	}

	// L8: one call moves the reports; the answer says who moved
	post := func(tok, userID string, body ports.TransferReportsRequest) httpResp {
		return f.authedJSON(t, http.MethodPost, "/api/v1/users/"+userID+"/reports/transfer", tok, body)
	}
	if r := post(owner.AccessToken, leaver.membershipID, ports.TransferReportsRequest{ManagerID: mgr.membershipID}); r.status != http.StatusUnprocessableEntity || errCodeOf(r) != "reason_required" {
		t.Errorf("no reason: %d %s, want 422 reason_required", r.status, r.body)
	}
	if r := post(owner.AccessToken, leaver.membershipID, ports.TransferReportsRequest{ManagerID: "not-a-uuid", Reason: "x"}); r.status != http.StatusBadRequest || errCodeOf(r) != "invalid_manager_id" {
		t.Errorf("bad manager id: %d %s, want 400 invalid_manager_id", r.status, r.body)
	}
	if r := post(f.loginToken(t, exec2.email, exec2.password), leaver.membershipID, ports.TransferReportsRequest{Reason: "x"}); r.status != http.StatusForbidden {
		t.Errorf("a member without identity.users.update: %d %s, want 403", r.status, r.body)
	}
	if r := post(owner.AccessToken, leaver.membershipID, ports.TransferReportsRequest{ManagerID: leaver.membershipID, Reason: "x"}); r.status != http.StatusUnprocessableEntity || errCodeOf(r) != "manager_not_eligible" {
		t.Errorf("to the leaver: %d %s, want 422 manager_not_eligible", r.status, r.body)
	}
	for _, e := range []createdMember{exec1, exec2} {
		if got := reportsTo(e.membershipID); got != leaver.membershipID {
			t.Errorf("a refused call moved %s to %q", e.membershipID, got)
		}
	}
	r := post(owner.AccessToken, leaver.membershipID, ports.TransferReportsRequest{Reason: "left the company"}) // default: the leaver's effective manager
	var res ports.TransferReportsResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &res) != nil {
		t.Fatalf("transfer: %d %s, want 200", r.status, r.body)
	}
	if got, want := slices.Sorted(slices.Values(res.Moved)), slices.Sorted(slices.Values([]string{exec1.membershipID, exec2.membershipID})); !slices.Equal(got, want) || len(res.Skipped) != 0 {
		t.Errorf("moved %v skipped %v, want both executives moved", res.Moved, res.Skipped)
	}
	for _, e := range []createdMember{exec1, exec2} {
		if got := reportsTo(e.membershipID); got != mgr.membershipID {
			t.Errorf("after the transfer %s reports to %q, want the leaver's manager %s", e.membershipID, got, mgr.membershipID)
		}
	}
	if r := post(owner.AccessToken, "00000000-0000-7000-8000-00000000dead", ports.TransferReportsRequest{Reason: "x"}); r.status != http.StatusNotFound {
		t.Errorf("an unknown member: %d %s, want 404", r.status, r.body)
	}

	// the default plan: a leaver with no plan in the call has the reports moved under the team lead
	// in the deactivation itself, and the answer says so
	leaver2 := f.createMember(t, owner, "leaver2")
	f.assignRole(t, owner.AccessToken, leaver2.membershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	exec3 := f.createMember(t, owner, "exec3")
	f.assignRole(t, owner.AccessToken, exec3.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	link(leaver2.membershipID, mgr.membershipID)
	link(exec3.membershipID, leaver2.membershipID)
	dec2 := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+leaver2.membershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "left the company"})
	var gone2 ports.UserDto
	if dec2.status != http.StatusOK || json.Unmarshal(dec2.body, &gone2) != nil || gone2.Handover == nil {
		t.Fatalf("deactivate with no plan: %d %s, want 200 with the hand-over", dec2.status, dec2.body)
	}
	if h := gone2.Handover.Reports; h.Moved != 1 || h.Skipped != 0 || h.To != mgr.membershipID {
		t.Errorf("reports %+v, want the one report moved to the team lead %s", h, mgr.membershipID)
	}
	if got := reportsTo(exec3.membershipID); got != mgr.membershipID {
		t.Errorf("after a default deactivation %s reports to %q, want the team lead %s", exec3.membershipID, got, mgr.membershipID)
	}
}
