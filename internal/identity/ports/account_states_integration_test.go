//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock; no
// time-dependent logic of the test's own.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079: a member is switched off (Inactive: still with the company, cannot sign in, no
// hand-over) or marked as left (an ex-employee, their work handed over); only a member who has
// left is reactivated.

func TestHTTP_SwitchOff_ThenSignInIsRefused(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "switchoff")
	m := f.CreateMember(t, owner, "paused")
	f.LoginToken(t, m.Email, m.Password) // signs in before

	r := f.SwitchOff(t, owner.AccessToken, m.MembershipID)
	f.WantStatus(t, "switch off", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.UserDto](t, r.Body); got.Status != "inactive" || got.MembershipID != m.MembershipID {
		t.Fatalf("switch-off answer: status %q member %s, want inactive %s", got.Status, got.MembershipID, m.MembershipID)
	}
	// review M7: the right password is told why (403 membership_switched_off) and is not counted;
	// a wrong one stays the generic 401
	f.WantSwitchedOff(t, "a switched-off member", m.Email, m.Password)
	f.WantSignInRefused(t, "a wrong password of a switched-off member", m.Email, "Wrong-Pass-2026!not-it")

	// a member who has left is not switched off: the way back is reactivation
	gone := f.CreateMember(t, owner, "gone")
	f.WantStatus(t, "mark as left", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+gone.MembershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "resigned"}), http.StatusOK)
	f.WantForbidden(t, "switching off a member who has left", f.SwitchOff(t, owner.AccessToken, gone.MembershipID), http.StatusConflict, ports.ErrCodeUserLeft)

	// the reason is required, as for every departure
	f.WantStatus(t, "switch off without a reason", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/switch-offs",
		owner.AccessToken, ports.SwitchOffUserRequest{}), http.StatusUnprocessableEntity)
}

// A switched-off manager keeps their reports and their leads stay theirs: nothing is handed over,
// and the hand-over queue (?assignee_status=left) does not list them.
func TestHTTP_SwitchOff_KeepsReportsAndLeads(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "switchkeeps")
	lead := f.CreateMember(t, owner, "lead")
	f.AssignRole(t, owner.AccessToken, lead.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead))
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.WantStatus(t, "manager link", f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+rep.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: lead.MembershipID}), http.StatusOK)
	held := f.SeedCrmLead(t, owner.TenantID, lead.MembershipID, "new")

	f.WantStatus(t, "switch off the team lead", f.SwitchOff(t, owner.AccessToken, lead.MembershipID), http.StatusOK)

	if got := f.GetUser(t, owner.AccessToken, rep.MembershipID).ReportsTo; got != lead.MembershipID {
		t.Fatalf("the report's manager after the switch-off: %v, want %s", got, lead.MembershipID)
	}
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads?assignee_status=left", owner.AccessToken, nil)
	f.WantStatus(t, "hand-over queue", r, http.StatusOK)
	var page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(r.Body, &page); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(page.Items, func(it struct {
		ID string `json:"id"`
	}) bool {
		return it.ID == held
	}) {
		t.Fatal("a switched-off member's lead is in the hand-over queue")
	}
	// a switched-off member may still be named a manager
	other := f.CreateMember(t, owner, "other")
	f.AssignRole(t, owner.AccessToken, other.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.WantStatus(t, "report to a switched-off manager", f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+other.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: lead.MembershipID}), http.StatusOK)
}

// POST /users/{id}/reports/transfer: a switched-off member may take the reports (still with the
// company); a member who has left may not (BFF 5m).
func TestHTTP_TransferReports_SwitchedOffTargetOnlyALeaverRefused(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "transferoff")
	teamLead := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead)
	exec := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	from := f.CreateMember(t, owner, "from")
	f.AssignRole(t, owner.AccessToken, from.MembershipID, teamLead)
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, owner.AccessToken, rep.MembershipID, exec)
	f.WantStatus(t, "manager link", f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+rep.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: from.MembershipID}), http.StatusOK)
	off := f.CreateMember(t, owner, "off")
	f.AssignRole(t, owner.AccessToken, off.MembershipID, teamLead)
	f.WantStatus(t, "switch off the new manager", f.SwitchOff(t, owner.AccessToken, off.MembershipID), http.StatusOK)
	left := f.CreateMember(t, owner, "left")
	f.AssignRole(t, owner.AccessToken, left.MembershipID, teamLead)
	f.WantStatus(t, "mark the other as left", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+left.MembershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "resigned"}), http.StatusOK)

	transfer := func(to string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+from.MembershipID+"/reports/transfer", owner.AccessToken,
			ports.TransferReportsRequest{ManagerID: to, Reason: "reorganised"})
	}
	f.WantForbidden(t, "a manager who left", transfer(left.MembershipID), http.StatusUnprocessableEntity, "manager_not_eligible")
	if got := f.GetUser(t, owner.AccessToken, rep.MembershipID).ReportsTo; got != from.MembershipID {
		t.Fatalf("a refused transfer moved the report to %v", got)
	}
	r := transfer(off.MembershipID)
	f.WantStatus(t, "a switched-off manager", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.TransferReportsResponse](t, r.Body); !slices.Equal(got.Moved, []string{rep.MembershipID}) || len(got.Skipped) != 0 {
		t.Fatalf("moved %v skipped %v, want the one report moved", got.Moved, got.Skipped)
	}
	if got := f.GetUser(t, owner.AccessToken, rep.MembershipID).ReportsTo; got != off.MembershipID {
		t.Fatalf("the report's manager after the transfer: %v, want %s", got, off.MembershipID)
	}
}

func TestHTTP_MarkLeft_ReplacesDeactivate(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "departures")
	m := f.CreateMember(t, owner, "leaver")

	f.WantStatus(t, "the old route", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/deactivate", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "resigned"}), http.StatusNotFound)
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "resigned"})
	f.WantStatus(t, "mark as left", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.UserDto](t, r.Body); got.Status != "left" {
		t.Fatalf("mark-as-left answer: status %q, want left", got.Status)
	}
	f.WantSignInRefused(t, "a member who has left", m.Email, m.Password)

	// a switched-off member leaves too
	off := f.CreateMember(t, owner, "offthenleft")
	f.WantStatus(t, "switch off", f.SwitchOff(t, owner.AccessToken, off.MembershipID), http.StatusOK)
	r = f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+off.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "did not return"})
	f.WantStatus(t, "mark a switched-off member as left", r, http.StatusOK)
	if got := hosttest.DecodeInto[ports.UserDto](t, r.Body); got.Status != "left" {
		t.Fatalf("status %q, want left", got.Status)
	}
}

func TestHTTP_Reactivate_SwitchedOffIs409UserNotLeft(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "notleft")
	m := f.CreateMember(t, owner, "paused")
	f.WantStatus(t, "switch off", f.SwitchOff(t, owner.AccessToken, m.MembershipID), http.StatusOK)

	f.WantForbidden(t, "reactivating a switched-off member", f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+m.MembershipID+"/reactivate",
		owner.AccessToken, nil), http.StatusConflict, ports.ErrCodeUserNotLeft)
	if u := f.GetUser(t, owner.AccessToken, m.MembershipID); u.Status != "inactive" {
		t.Fatalf("after the refused reactivation: %q, want inactive", u.Status)
	}
	f.WantSwitchedOff(t, "the refused reactivation issued nothing", m.Email, m.Password)
}
