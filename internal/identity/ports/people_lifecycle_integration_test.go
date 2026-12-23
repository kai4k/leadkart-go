//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 section 2.5 as amended by ADR 0077 end to end: a leaver is deactivated at once, never
// blocked (L1), their pending requests are cancelled and their reports move per the plan (a
// report that cannot move stays); the reports of an inactive manager stay decidable by the
// nearest active manager above them (W10, ADR 0069 D8 as amended), including in the real
// approver-queue SQL; and one call still moves what a hand-over left (L8).

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_LeaverLifecycle_DeactivateNeverBlocksAndOneCallMovesTheReports(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "leaver")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	p := permission.IdentityPermissions

	mgr := f.CreateMember(t, owner, "mgr")
	f.AssignRole(t, owner.AccessToken, mgr.MembershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	leaver := f.CreateMember(t, owner, "leaver")
	f.AssignRole(t, owner.AccessToken, leaver.MembershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	exec1 := f.CreateMember(t, owner, "exec1")
	f.AssignRole(t, owner.AccessToken, exec1.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	exec2 := f.CreateMember(t, owner, "exec2")
	f.AssignRole(t, owner.AccessToken, exec2.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	link := func(sub, manager string) {
		t.Helper()
		if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+sub+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: manager}); r.Status != http.StatusOK {
			t.Fatalf("link %s -> %s: %d %s", sub, manager, r.Status, r.Body)
		}
	}
	link(leaver.MembershipID, mgr.MembershipID)
	link(exec1.MembershipID, leaver.MembershipID)
	link(exec2.MembershipID, leaver.MembershipID)
	mgrTok := f.LoginToken(t, mgr.Email, mgr.Password)
	exec1Tok := f.LoginToken(t, exec1.Email, exec1.Password)

	reportsTo := func(id string) string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+id, owner.AccessToken, nil)
		var u ports.UserDto
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &u) != nil {
			t.Fatalf("get user %s: %d %s", id, r.Status, r.Body)
		}
		return u.ReportsTo
	}

	// L1 and ADR 0077: the leaver holds a lead, has reports and has raised a request; deactivation
	// is never blocked and cancels the request. The plan names a receiver for the reports who is
	// no more senior than they are, so each report is skipped and stays under the inactive leaver
	// (the state a failed hand-over leaves). The lead stays with the leaver until the worker moves it.
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, leaver.MembershipID)
	leaverTok := f.LoginToken(t, leaver.Email, leaver.Password)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests", leaverTok,
		ports.CreatePermissionRequestRequest{Permission: p.Crm.Leads.ReadAll, DurationDays: 7, Reason: hosttest.ElevationReason}); r.Status != http.StatusCreated {
		t.Fatalf("the leaver raises a request: %d %s", r.Status, r.Body)
	}
	// the receiver's role is named, not left to createMember's default (LVR-M18): a Sales Executive is
	// exactly as senior as the reports, so the skip rests on that rule and no other
	peer := f.CreateMember(t, owner, "peer")
	f.AssignRole(t, owner.AccessToken, peer.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	dec := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.MembershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{
			Reason:   "left the company",
			Handover: &ports.HandoverRequestDto{ReportsToMembershipID: peer.MembershipID},
		})
	var gone ports.UserDto
	if dec.Status != http.StatusOK || json.Unmarshal(dec.Body, &gone) != nil || gone.Handover == nil {
		t.Fatalf("deactivate a manager who holds leads and reports: %d %s, want 200 (never blocked) with the hand-over", dec.Status, dec.Body)
	}
	if h := gone.Handover; h.RequestsCancelled != 1 || h.Reports.Moved != 0 || h.Reports.Skipped != 2 {
		t.Errorf("hand-over %+v, want the leaver's request cancelled and both reports skipped", h)
	}
	for _, e := range []hosttest.CreatedMember{exec1, exec2} {
		if got := reportsTo(e.MembershipID); got != leaver.MembershipID {
			t.Errorf("after the deactivation %s reports to %q, want %s (a skipped report stays)", e.MembershipID, got, leaver.MembershipID)
		}
	}
	if got := reportsTo(leaver.MembershipID); got != mgr.MembershipID {
		t.Errorf("the leaver's own manager link is %q, want %s", got, mgr.MembershipID)
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+lead, mgrTok, nil); r.Status != http.StatusOK {
		t.Errorf("the manager above the leaver reads the leaver's lead: %d %s, want 200", r.Status, r.Body)
	}

	// W10: the requester's manager has left, so the nearest active member above decides (queue SQL included)
	sub := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests", exec1Tok,
		ports.CreatePermissionRequestRequest{Permission: p.Crm.Leads.Assign, Reason: hosttest.ElevationReason})
	var created ports.CreatePermissionRequestResponse
	if sub.Status != http.StatusCreated || json.Unmarshal(sub.Body, &created) != nil {
		t.Fatalf("submit a permission request: %d %s", sub.Status, sub.Body)
	}
	q := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests?role=approver", mgrTok, nil)
	var queue ports.ListPermissionRequestsResponse
	if q.Status != http.StatusOK || json.Unmarshal(q.Body, &queue) != nil {
		t.Fatalf("approver queue: %d %s", q.Status, q.Body)
	}
	ids := make([]string, 0, len(queue.Requests))
	for _, r := range queue.Requests {
		ids = append(ids, r.ID)
	}
	if !slices.Contains(ids, created.RequestID) {
		t.Fatalf("the manager above the leaver does not see the report's request in the approver queue: %v", ids)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+created.RequestID+"/approve", mgrTok,
		ports.ApprovePermissionRequestRequest{DecisionReason: "covering for the leaver"}); r.Status != http.StatusOK {
		t.Fatalf("the effective manager approves: %d %s, want 200", r.Status, r.Body)
	}

	// L8: one call moves the reports; the answer says who moved
	post := func(tok, userID string, body ports.TransferReportsRequest) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+userID+"/reports/transfer", tok, body)
	}
	if r := post(owner.AccessToken, leaver.MembershipID, ports.TransferReportsRequest{ManagerID: mgr.MembershipID}); r.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(r) != "reason_required" {
		t.Errorf("no reason: %d %s, want 422 reason_required", r.Status, r.Body)
	}
	if r := post(owner.AccessToken, leaver.MembershipID, ports.TransferReportsRequest{ManagerID: "not-a-uuid", Reason: "x"}); r.Status != http.StatusBadRequest || hosttest.ErrCodeOf(r) != "invalid_manager_id" {
		t.Errorf("bad manager id: %d %s, want 400 invalid_manager_id", r.Status, r.Body)
	}
	if r := post(f.LoginToken(t, exec2.Email, exec2.Password), leaver.MembershipID, ports.TransferReportsRequest{Reason: "x"}); r.Status != http.StatusForbidden {
		t.Errorf("a member without identity.users.update: %d %s, want 403", r.Status, r.Body)
	}
	if r := post(owner.AccessToken, leaver.MembershipID, ports.TransferReportsRequest{ManagerID: leaver.MembershipID, Reason: "x"}); r.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(r) != "manager_not_eligible" {
		t.Errorf("to the leaver: %d %s, want 422 manager_not_eligible", r.Status, r.Body)
	}
	for _, e := range []hosttest.CreatedMember{exec1, exec2} {
		if got := reportsTo(e.MembershipID); got != leaver.MembershipID {
			t.Errorf("a refused call moved %s to %q", e.MembershipID, got)
		}
	}
	r := post(owner.AccessToken, leaver.MembershipID, ports.TransferReportsRequest{Reason: "left the company"}) // default: the leaver's effective manager
	var res ports.TransferReportsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &res) != nil {
		t.Fatalf("transfer: %d %s, want 200", r.Status, r.Body)
	}
	if got, want := slices.Sorted(slices.Values(res.Moved)), slices.Sorted(slices.Values([]string{exec1.MembershipID, exec2.MembershipID})); !slices.Equal(got, want) || len(res.Skipped) != 0 {
		t.Errorf("moved %v skipped %v, want both executives moved", res.Moved, res.Skipped)
	}
	for _, e := range []hosttest.CreatedMember{exec1, exec2} {
		if got := reportsTo(e.MembershipID); got != mgr.MembershipID {
			t.Errorf("after the transfer %s reports to %q, want the leaver's manager %s", e.MembershipID, got, mgr.MembershipID)
		}
	}
	if r := post(owner.AccessToken, "00000000-0000-7000-8000-00000000dead", ports.TransferReportsRequest{Reason: "x"}); r.Status != http.StatusNotFound {
		t.Errorf("an unknown member: %d %s, want 404", r.Status, r.Body)
	}

	// the default plan: a leaver with no plan in the call has the reports moved under the team lead
	// in the deactivation itself, and the answer says so
	leaver2 := f.CreateMember(t, owner, "leaver2")
	f.AssignRole(t, owner.AccessToken, leaver2.MembershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	exec3 := f.CreateMember(t, owner, "exec3")
	f.AssignRole(t, owner.AccessToken, exec3.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	link(leaver2.MembershipID, mgr.MembershipID)
	link(exec3.MembershipID, leaver2.MembershipID)
	dec2 := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+leaver2.MembershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "left the company"})
	var gone2 ports.UserDto
	if dec2.Status != http.StatusOK || json.Unmarshal(dec2.Body, &gone2) != nil || gone2.Handover == nil {
		t.Fatalf("deactivate with no plan: %d %s, want 200 with the hand-over", dec2.Status, dec2.Body)
	}
	if h := gone2.Handover.Reports; h.Moved != 1 || h.Skipped != 0 || h.To != mgr.MembershipID {
		t.Errorf("reports %+v, want the one report moved to the team lead %s", h, mgr.MembershipID)
	}
	if got := reportsTo(exec3.MembershipID); got != mgr.MembershipID {
		t.Errorf("after a default deactivation %s reports to %q, want the team lead %s", exec3.MembershipID, got, mgr.MembershipID)
	}
}
