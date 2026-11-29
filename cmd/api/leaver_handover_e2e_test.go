//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0077 end to end on the wired API: one deactivation settles, in its own transaction, what
// identity owns (the leaver's reports move under the team lead, their pending permission requests
// end Cancelled with their cause, the plan is stored and answered), refuses a bad receiver without
// writing anything, and previews what it would do. The leads and tasks move from the outbox in the
// worker (covered by the module handler tests).

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestE2E_LeaverHandover_SettlesReportsAndRequestsAndRefusesABadReceiver(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "leavers")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }
	reportsTo := func(member, manager string) {
		t.Helper()
		if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+member+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: manager}); r.status != http.StatusOK {
			t.Fatalf("manager link: %d %s", r.status, r.body)
		}
	}
	mk := func(name, roleName string) (createdMember, string) {
		m := f.createMember(t, owner, name)
		f.assignRole(t, owner.AccessToken, m.membershipID, roleID(roleName))
		return m, f.loginToken(t, m.email, m.password)
	}
	manager, _ := mk("mgr", role.SystemRoles.Tenant.SalesManager)
	leaver, leaverTok := mk("leaver", role.SystemRoles.Tenant.TeamLead)
	rep, _ := mk("rep", role.SystemRoles.Tenant.SalesExecutive)
	stranger, _ := mk("stranger", role.SystemRoles.Tenant.SalesManager) // can work leads and tasks
	cannot, _ := mk("cannot", role.SystemRoles.Tenant.HrExecutive)      // works tasks, not leads
	reportsTo(leaver.membershipID, manager.membershipID)
	reportsTo(rep.membershipID, leaver.membershipID)

	// the leaver raises a permission request that will be left waiting
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/permission-requests", leaverTok, ports.CreatePermissionRequestRequest{
		Permission: permission.IdentityPermissions.Crm.Leads.ReadAll, DurationDays: 7, Reason: "needed for the quarterly close",
	}); r.status != http.StatusCreated {
		t.Fatalf("raise a request: %d %s", r.status, r.body)
	}

	// the preview counts what the deactivation would do
	pr := f.authedJSON(t, http.MethodGet, "/api/v1/users/"+leaver.membershipID+"/handover-previews", owner.AccessToken, nil)
	var preview ports.HandoverPreviewDto
	if pr.status != http.StatusOK || json.Unmarshal(pr.body, &preview) != nil {
		t.Fatalf("preview: %d %s", pr.status, pr.body)
	}
	if preview.EffectiveManager != manager.membershipID || preview.DirectReports != 1 || preview.PendingRequestsRaised != 1 {
		t.Fatalf("preview: %+v", preview)
	}

	// a receiver who is not an active member is refused and nothing is written
	bad := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.membershipID+"/deactivate", owner.AccessToken, ports.DeactivateUserRequest{
		Reason:   "resigned",
		Handover: &ports.HandoverRequestDto{Work: ports.HandoverWorkDto{To: "member", MembershipID: leaver.membershipID}},
	})
	if bad.status != http.StatusUnprocessableEntity {
		t.Fatalf("the leaver as their own receiver: %d %s, want 422", bad.status, bad.body)
	}
	if code := errCodeOf(bad); code != ports.ErrCodeAssigneeNotEligible {
		t.Errorf("code %q, want %s", code, ports.ErrCodeAssigneeNotEligible)
	}
	// a receiver who cannot work leads and tasks is refused with a field error
	lacking := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.membershipID+"/deactivate", owner.AccessToken, ports.DeactivateUserRequest{
		Reason:   "resigned",
		Handover: &ports.HandoverRequestDto{Work: ports.HandoverWorkDto{To: "member", MembershipID: cannot.membershipID}},
	})
	if lacking.status != http.StatusUnprocessableEntity || errCodeOf(lacking) != ports.ErrCodeAssigneeNotEligible {
		t.Fatalf("a receiver without the permissions: %d %s", lacking.status, lacking.body)
	}
	var still ports.UserDto
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/users/"+leaver.membershipID, owner.AccessToken, nil); json.Unmarshal(r.body, &still) != nil || still.Status != "active" {
		t.Fatalf("a refused plan deactivated the member: %s", r.body)
	}

	// the deactivation with a plan answers the user with its handover
	ok := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.membershipID+"/deactivate", owner.AccessToken, ports.DeactivateUserRequest{
		Reason:   "resigned",
		Handover: &ports.HandoverRequestDto{Work: ports.HandoverWorkDto{To: "member", MembershipID: stranger.membershipID}},
	})
	var user ports.UserDto
	if ok.status != http.StatusOK || json.Unmarshal(ok.body, &user) != nil {
		t.Fatalf("deactivate: %d %s", ok.status, ok.body)
	}
	if user.Status != "inactive" || user.Handover == nil {
		t.Fatalf("answer: %s", ok.body)
	}
	if h := user.Handover; h.Status != "running" || h.RequestsCancelled != 1 || h.Reports.Moved != 1 || h.Reports.To != manager.membershipID {
		t.Fatalf("handover: %+v", h)
	}
	// the report now reports to the team lead
	var repUser ports.UserDto
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/users/"+rep.membershipID, owner.AccessToken, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &repUser) != nil || repUser.ReportsTo != manager.membershipID {
		t.Fatalf("the report did not move under the team lead: %s", r.body)
	}

	// the member list carries the handover of each inactive row (the Team "Work waiting" flag), and an
	// active page carries none
	var inactive ports.ListUsersResponse
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/users?status=inactive", owner.AccessToken, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &inactive) != nil {
		t.Fatalf("list inactive: %d %s", r.status, r.body)
	}
	var listed *ports.UserDto
	for i := range inactive.Users {
		if inactive.Users[i].MembershipID == leaver.membershipID {
			listed = &inactive.Users[i]
		}
	}
	if listed == nil || listed.Handover == nil || listed.Handover.ID != user.Handover.ID || listed.Handover.Status != "running" {
		t.Fatalf("the inactive list row of the leaver: %+v", listed)
	}
	var active ports.ListUsersResponse
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/users", owner.AccessToken, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &active) != nil {
		t.Fatalf("list active: %d %s", r.status, r.body)
	}
	for _, u := range active.Users {
		if u.Handover != nil {
			t.Fatalf("an active row carries a handover: %+v", u)
		}
	}
}
