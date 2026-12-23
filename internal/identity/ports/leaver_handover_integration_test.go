//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0077 end to end on the wired API: one deactivation settles, in its own transaction, what
// identity owns (the leaver's reports move under the team lead, their pending permission requests
// end Cancelled with their cause, the plan is stored and answered), refuses a bad receiver without
// writing anything, and previews what it would do. The leads and tasks move from the outbox in the
// worker (covered by the module handler tests).

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_LeaverHandover_SettlesReportsAndRequestsAndRefusesABadReceiver(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "leavers")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	reportsTo := func(member, manager string) {
		t.Helper()
		if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+member+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: manager}); r.Status != http.StatusOK {
			t.Fatalf("manager link: %d %s", r.Status, r.Body)
		}
	}
	mk := func(name, roleName string) (hosttest.CreatedMember, string) {
		m := f.CreateMember(t, owner, name)
		f.AssignRole(t, owner.AccessToken, m.MembershipID, roleID(roleName))
		return m, f.LoginToken(t, m.Email, m.Password)
	}
	manager, _ := mk("mgr", role.SystemRoles.Tenant.SalesManager)
	leaver, leaverTok := mk("leaver", role.SystemRoles.Tenant.TeamLead)
	rep, _ := mk("rep", role.SystemRoles.Tenant.SalesExecutive)
	stranger, _ := mk("stranger", role.SystemRoles.Tenant.SalesManager) // can work leads and tasks
	cannot, _ := mk("cannot", role.SystemRoles.Tenant.HrExecutive)      // works tasks, not leads
	reportsTo(leaver.MembershipID, manager.MembershipID)
	reportsTo(rep.MembershipID, leaver.MembershipID)

	// the leaver raises a permission request that will be left waiting
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests", leaverTok, ports.CreatePermissionRequestRequest{
		Permission: permission.IdentityPermissions.Crm.Leads.ReadAll, DurationDays: 7, Reason: "needed for the quarterly close",
	}); r.Status != http.StatusCreated {
		t.Fatalf("raise a request: %d %s", r.Status, r.Body)
	}

	// the preview counts what the deactivation would do
	pr := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+leaver.MembershipID+"/handover-previews", owner.AccessToken, nil)
	var preview ports.HandoverPreviewDto
	if pr.Status != http.StatusOK || json.Unmarshal(pr.Body, &preview) != nil {
		t.Fatalf("preview: %d %s", pr.Status, pr.Body)
	}
	if preview.EffectiveManager != manager.MembershipID || preview.DirectReports != 1 || preview.PendingRequestsRaised != 1 {
		t.Fatalf("preview: %+v", preview)
	}

	// a receiver who is not an active member is refused and nothing is written
	bad := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{
		Reason:   "resigned",
		Handover: &ports.HandoverRequestDto{Work: ports.HandoverWorkDto{To: "member", MembershipID: leaver.MembershipID}},
	})
	if bad.Status != http.StatusUnprocessableEntity {
		t.Fatalf("the leaver as their own receiver: %d %s, want 422", bad.Status, bad.Body)
	}
	if code := hosttest.ErrCodeOf(bad); code != ports.ErrCodeAssigneeNotEligible {
		t.Errorf("code %q, want %s", code, ports.ErrCodeAssigneeNotEligible)
	}
	// a receiver who cannot work leads and tasks is refused with a field error
	lacking := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{
		Reason:   "resigned",
		Handover: &ports.HandoverRequestDto{Work: ports.HandoverWorkDto{To: "member", MembershipID: cannot.MembershipID}},
	})
	if lacking.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(lacking) != ports.ErrCodeAssigneeNotEligible {
		t.Fatalf("a receiver without the permissions: %d %s", lacking.Status, lacking.Body)
	}
	var still ports.UserDto
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+leaver.MembershipID, owner.AccessToken, nil); json.Unmarshal(r.Body, &still) != nil || still.Status != "active" {
		t.Fatalf("a refused plan deactivated the member: %s", r.Body)
	}

	// the deactivation with a plan answers the user with its handover
	ok := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{
		Reason:   "resigned",
		Handover: &ports.HandoverRequestDto{Work: ports.HandoverWorkDto{To: "member", MembershipID: stranger.MembershipID}},
	})
	var user ports.UserDto
	if ok.Status != http.StatusOK || json.Unmarshal(ok.Body, &user) != nil {
		t.Fatalf("deactivate: %d %s", ok.Status, ok.Body)
	}
	if user.Status != "left" || user.Handover == nil {
		t.Fatalf("answer: %s", ok.Body)
	}
	if h := user.Handover; h.Status != "running" || h.RequestsCancelled != 1 || h.Reports.Moved != 1 || h.Reports.To != manager.MembershipID {
		t.Fatalf("handover: %+v", h)
	}
	// the report now reports to the team lead
	var repUser ports.UserDto
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+rep.MembershipID, owner.AccessToken, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &repUser) != nil || repUser.ReportsTo != manager.MembershipID {
		t.Fatalf("the report did not move under the team lead: %s", r.Body)
	}

	// the member list carries the handover of each left row (the Team "Work waiting" flag), and an
	// active page carries none
	var inactive ports.ListUsersResponse
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users?status=left", owner.AccessToken, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &inactive) != nil {
		t.Fatalf("list left: %d %s", r.Status, r.Body)
	}
	var listed *ports.UserDto
	for i := range inactive.Users {
		if inactive.Users[i].MembershipID == leaver.MembershipID {
			listed = &inactive.Users[i]
		}
	}
	if listed == nil || listed.Handover == nil || listed.Handover.ID != user.Handover.ID || listed.Handover.Status != "running" {
		t.Fatalf("the left list row of the leaver: %+v", listed)
	}
	var active ports.ListUsersResponse
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users", owner.AccessToken, nil); r.Status != http.StatusOK || json.Unmarshal(r.Body, &active) != nil {
		t.Fatalf("list active: %d %s", r.Status, r.Body)
	}
	for _, u := range active.Users {
		if u.Handover != nil {
			t.Fatalf("an active row carries a handover: %+v", u)
		}
	}
}
