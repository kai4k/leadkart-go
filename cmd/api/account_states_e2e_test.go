//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the injected clock; no
// time-dependent logic of the test's own.

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// ADR 0079: a member is switched off (Inactive: still with the company, cannot sign in, no
// hand-over) or marked as left (an ex-employee, their work handed over); only a member who has
// left is reactivated.

func (f e2eFixture) switchOff(t *testing.T, token, membershipID string) httpResp {
	t.Helper()
	return f.authedJSON(t, http.MethodPost, "/api/v1/users/"+membershipID+"/switch-offs", token, ports.SwitchOffUserRequest{Reason: "on long leave"})
}

func TestE2E_SwitchOff_ThenSignInIsRefused(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "switchoff")
	m := f.createMember(t, owner, "paused")
	f.loginToken(t, m.email, m.password) // signs in before

	r := f.switchOff(t, owner.AccessToken, m.membershipID)
	f.wantStatus(t, "switch off", r, http.StatusOK)
	if got := decodeInto[ports.UserDto](t, r.body); got.Status != "inactive" || got.MembershipID != m.membershipID {
		t.Fatalf("switch-off answer: status %q member %s, want inactive %s", got.Status, got.MembershipID, m.membershipID)
	}
	// review M7: the right password is told why (403 membership_switched_off) and is not counted;
	// a wrong one stays the generic 401
	f.wantSwitchedOff(t, "a switched-off member", m.email, m.password)
	f.wantSignInRefused(t, "a wrong password of a switched-off member", m.email, "Wrong-Pass-2026!not-it")

	// a member who has left is not switched off: the way back is reactivation
	gone := f.createMember(t, owner, "gone")
	f.wantStatus(t, "mark as left", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+gone.membershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "resigned"}), http.StatusOK)
	f.wantForbidden(t, "switching off a member who has left", f.switchOff(t, owner.AccessToken, gone.membershipID), http.StatusConflict, ports.ErrCodeUserLeft)

	// the reason is required, as for every departure
	f.wantStatus(t, "switch off without a reason", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+m.membershipID+"/switch-offs",
		owner.AccessToken, ports.SwitchOffUserRequest{}), http.StatusUnprocessableEntity)
}

// A switched-off manager keeps their reports and their leads stay theirs: nothing is handed over,
// and the hand-over queue (?assignee_status=left) does not list them.
func TestE2E_SwitchOff_KeepsReportsAndLeads(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "switchkeeps")
	lead := f.createMember(t, owner, "lead")
	f.assignRole(t, owner.AccessToken, lead.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead))
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.wantStatus(t, "manager link", f.authedJSON(t, http.MethodPut, "/api/v1/users/"+rep.membershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: lead.membershipID}), http.StatusOK)
	held := f.seedCrmLead(t, owner.TenantID, lead.membershipID, "new")

	f.wantStatus(t, "switch off the team lead", f.switchOff(t, owner.AccessToken, lead.membershipID), http.StatusOK)

	if got := f.getUser(t, owner.AccessToken, rep.membershipID).ReportsTo; got != lead.membershipID {
		t.Fatalf("the report's manager after the switch-off: %v, want %s", got, lead.membershipID)
	}
	r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads?assignee_status=left", owner.AccessToken, nil)
	f.wantStatus(t, "hand-over queue", r, http.StatusOK)
	var page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(r.body, &page); err != nil {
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
	other := f.createMember(t, owner, "other")
	f.assignRole(t, owner.AccessToken, other.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.wantStatus(t, "report to a switched-off manager", f.authedJSON(t, http.MethodPut, "/api/v1/users/"+other.membershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: lead.membershipID}), http.StatusOK)
}

// POST /users/{id}/reports/transfer: a switched-off member may take the reports (still with the
// company); a member who has left may not (BFF 5m).
func TestE2E_TransferReports_SwitchedOffTargetOnlyALeaverRefused(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "transferoff")
	teamLead := f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead)
	exec := f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	from := f.createMember(t, owner, "from")
	f.assignRole(t, owner.AccessToken, from.membershipID, teamLead)
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, exec)
	f.wantStatus(t, "manager link", f.authedJSON(t, http.MethodPut, "/api/v1/users/"+rep.membershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: from.membershipID}), http.StatusOK)
	off := f.createMember(t, owner, "off")
	f.assignRole(t, owner.AccessToken, off.membershipID, teamLead)
	f.wantStatus(t, "switch off the new manager", f.switchOff(t, owner.AccessToken, off.membershipID), http.StatusOK)
	left := f.createMember(t, owner, "left")
	f.assignRole(t, owner.AccessToken, left.membershipID, teamLead)
	f.wantStatus(t, "mark the other as left", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+left.membershipID+"/departures", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "resigned"}), http.StatusOK)

	transfer := func(to string) httpResp {
		return f.authedJSON(t, http.MethodPost, "/api/v1/users/"+from.membershipID+"/reports/transfer", owner.AccessToken,
			ports.TransferReportsRequest{ManagerID: to, Reason: "reorganised"})
	}
	f.wantForbidden(t, "a manager who left", transfer(left.membershipID), http.StatusUnprocessableEntity, "manager_not_eligible")
	if got := f.getUser(t, owner.AccessToken, rep.membershipID).ReportsTo; got != from.membershipID {
		t.Fatalf("a refused transfer moved the report to %v", got)
	}
	r := transfer(off.membershipID)
	f.wantStatus(t, "a switched-off manager", r, http.StatusOK)
	if got := decodeInto[ports.TransferReportsResponse](t, r.body); !slices.Equal(got.Moved, []string{rep.membershipID}) || len(got.Skipped) != 0 {
		t.Fatalf("moved %v skipped %v, want the one report moved", got.Moved, got.Skipped)
	}
	if got := f.getUser(t, owner.AccessToken, rep.membershipID).ReportsTo; got != off.membershipID {
		t.Fatalf("the report's manager after the transfer: %v, want %s", got, off.membershipID)
	}
}

func TestE2E_MarkLeft_ReplacesDeactivate(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "departures")
	m := f.createMember(t, owner, "leaver")

	f.wantStatus(t, "the old route", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+m.membershipID+"/deactivate", owner.AccessToken,
		ports.MarkUserLeftRequest{Reason: "resigned"}), http.StatusNotFound)
	r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+m.membershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "resigned"})
	f.wantStatus(t, "mark as left", r, http.StatusOK)
	if got := decodeInto[ports.UserDto](t, r.body); got.Status != "left" {
		t.Fatalf("mark-as-left answer: status %q, want left", got.Status)
	}
	f.wantSignInRefused(t, "a member who has left", m.email, m.password)

	// a switched-off member leaves too
	off := f.createMember(t, owner, "offthenleft")
	f.wantStatus(t, "switch off", f.switchOff(t, owner.AccessToken, off.membershipID), http.StatusOK)
	r = f.authedJSON(t, http.MethodPost, "/api/v1/users/"+off.membershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "did not return"})
	f.wantStatus(t, "mark a switched-off member as left", r, http.StatusOK)
	if got := decodeInto[ports.UserDto](t, r.body); got.Status != "left" {
		t.Fatalf("status %q, want left", got.Status)
	}
}

func TestE2E_Reactivate_SwitchedOffIs409UserNotLeft(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "notleft")
	m := f.createMember(t, owner, "paused")
	f.wantStatus(t, "switch off", f.switchOff(t, owner.AccessToken, m.membershipID), http.StatusOK)

	f.wantForbidden(t, "reactivating a switched-off member", f.authedJSON(t, http.MethodPost, "/api/v1/users/"+m.membershipID+"/reactivate",
		owner.AccessToken, nil), http.StatusConflict, ports.ErrCodeUserNotLeft)
	if u := f.getUser(t, owner.AccessToken, m.membershipID); u.Status != "inactive" {
		t.Fatalf("after the refused reactivation: %q, want inactive", u.Status)
	}
	f.wantSwitchedOff(t, "the refused reactivation issued nothing", m.email, m.password)
}
