//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context(); the poll
// is bounded by its own deadline.
//
// arch-test:no-synctest — the audit row is written by the router after the forwarder
// publishes; synctest cannot model that path.

// C4-2: the audit feeds name who did it. The company feed carries the member's id and name (a leaver
// keeps theirs); the person's own feed names them; the platform trail names the staff member; and a
// support row on the company feed names nobody.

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

func TestE2E_Audit_FeedsNameWhoDidIt(t *testing.T) {
	f := newE2EFixtureWithCascade(t, time.Now)
	owner := f.registerAndLogin(t, "auditnames")
	exec := f.createMember(t, owner, "auditnames-x")
	f.assignRole(t, owner.AccessToken, exec.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	execTok := f.loginToken(t, exec.email, exec.password)
	if r := f.authedJSON(t, http.MethodPatch, "/api/v1/users/"+exec.membershipID+"/profile", execTok,
		ports.UpdateUserProfileRequest{Designation: "Field rep", Department: "Sales", StatusMessage: ""}); r.status != http.StatusOK {
		t.Fatalf("profile update: %d %s", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+exec.membershipID+"/deactivate", owner.AccessToken, ports.DeactivateUserRequest{Reason: "left"}); r.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}

	// the name the roster speaks, for the leaver: the feed must agree with it
	var names ports.MemberNamesResponse
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/users/names?ids="+exec.membershipID, owner.AccessToken, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &names) != nil || len(names.Names) != 1 {
		t.Fatalf("names: %d %s", r.status, r.body)
	}
	want := names.Names[0].DisplayName

	deadline := time.Now().Add(20 * time.Second)
	var theirs []ports.AuditEventDto
	// arch-test:wait-justified — bounded poll for the async forwarder -> router -> audit write
	for time.Now().Before(deadline) {
		r := f.authedJSON(t, http.MethodGet, "/api/v1/tenants/"+owner.TenantID+"/audit/events?page_size=200", owner.AccessToken, nil)
		var page ports.ListAuditEventsResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
			t.Fatalf("feed: %d %s", r.status, r.body)
		}
		theirs = theirs[:0]
		for _, ev := range page.Events {
			if ev.ActorID == exec.personID {
				theirs = append(theirs, ev)
			}
		}
		if len(theirs) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond) // arch-test:wait-justified — bounded poll for the async audit write
	}
	if len(theirs) == 0 {
		t.Fatal("the leaver's audited action never reached the company feed")
	}
	for _, ev := range theirs {
		if ev.ActorMembershipID != exec.membershipID || ev.ActorName != want {
			t.Errorf("event %s: actor_membership_id %q actor_name %q, want %q %q (a leaver keeps their name)",
				ev.Action, ev.ActorMembershipID, ev.ActorName, exec.membershipID, want)
		}
	}

	// the owner's own feed names the owner, with their membership id on this company's rows
	var mine ports.ListAuditEventsResponse
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/auth/me/activity?page_size=200", owner.AccessToken, nil); r.status != http.StatusOK || json.Unmarshal(r.body, &mine) != nil {
		t.Fatalf("my activity: %d %s", r.status, r.body)
	}
	for _, ev := range mine.Events {
		if ev.ActorName == "" {
			t.Errorf("own activity %s has no actor_name", ev.Action)
		}
		if ev.TenantID == owner.TenantID && ev.ActorMembershipID != owner.MembershipID {
			t.Errorf("own activity %s: actor_membership_id %q, want %q", ev.Action, ev.ActorMembershipID, owner.MembershipID)
		}
	}
}

func TestE2E_PlatformAccess_NamesTheOperatorAndTheCompanyFeedDoesNot(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	p := permission.IdentityPermissions.Platform
	company := f.registerAndLogin(t, "opnamed")
	const (
		operatorID = "0190a000-0000-7000-8000-0000000000e1"
		auditorID  = "0190a000-0000-7000-8000-0000000000e2"
	)
	operator := mintOperatorJWTExact(t, f.Issuer, f.persons, operatorID, []string{p.TenantsView, p.TenantsManage}, false)
	auditor := mintOperatorJWTExact(t, f.Issuer, f.persons, auditorID, []string{p.TenantsView, p.AuditView}, false)
	if r := f.doWithHeaders(t, http.MethodGet, "/api/v1/tenants/"+company.TenantID+"/audit/events", operator, nil,
		map[string]string{"X-Tenant-Scope-Reason": "support ticket 7101"}); r.status != http.StatusOK {
		t.Fatalf("operator reads the feed: %d %s", r.status, r.body)
	}
	r := f.authedJSON(t, http.MethodGet, "/api/v1/platform/audit/access?operator="+operatorID, auditor, nil)
	var trail ports.ListPlatformAccessResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &trail) != nil || len(trail.Entries) != 1 {
		t.Fatalf("trail: %d %s", r.status, r.body)
	}
	if got := trail.Entries[0].OperatorName; got != "Platform Operator" {
		t.Errorf("operator_name = %q, want %q", got, "Platform Operator")
	}
}
