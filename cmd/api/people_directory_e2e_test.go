//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 5.1 / V11 end to end: the users list narrows by direct reports, manager state and role
// (the leaver screen's "reports to an inactive manager" flag); and names resolve for attribution,
// inactive members included, with nothing but id, display name and status, and never another
// company's members.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestE2E_UsersList_FiltersForTheLeaverScreen(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "dirfilt")
	teamLeadRole := f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead)
	execRole := f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)

	lead := f.createMember(t, owner, "lead")
	f.assignRole(t, owner.AccessToken, lead.membershipID, teamLeadRole)
	e1 := f.createMember(t, owner, "e1")
	e2 := f.createMember(t, owner, "e2")
	for _, e := range []createdMember{e1, e2} {
		f.assignRole(t, owner.AccessToken, e.membershipID, execRole)
		if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+e.membershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: lead.membershipID}); r.status != http.StatusOK {
			t.Fatalf("link: %d %s", r.status, r.body)
		}
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+e2.membershipID+"/deactivate", owner.AccessToken, ports.DeactivateUserRequest{Reason: "left"}); r.status != http.StatusOK {
		t.Fatalf("deactivate e2: %d %s", r.status, r.body)
	}

	list := func(query string) ([]string, httpResp) {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/users?page_size=200&"+query, owner.AccessToken, nil)
		var l ports.ListUsersResponse
		if r.status == http.StatusOK && json.Unmarshal(r.body, &l) != nil {
			t.Fatalf("decode: %s", r.body)
		}
		out := make([]string, 0, len(l.Users))
		for _, u := range l.Users {
			out = append(out, u.MembershipID)
		}
		slices.Sort(out)
		return out, r
	}
	sorted := func(ids ...string) []string { slices.Sort(ids); return ids }
	check := func(name, query string, want ...string) {
		t.Helper()
		got, r := list(query)
		if r.status != http.StatusOK || !slices.Equal(got, sorted(want...)) {
			t.Errorf("%s (?%s): %d %v, want %v", name, query, r.status, got, sorted(want...))
		}
	}

	check("a leaver's reports: any status unless one is named", "reports_to="+lead.membershipID, e1.membershipID, e2.membershipID)
	check("direct reports, active only", "reports_to="+lead.membershipID+"&status=active", e1.membershipID)
	check("direct reports, inactive only", "reports_to="+lead.membershipID+"&status=inactive", e2.membershipID)
	check("holders of a role, every status", "role="+teamLeadRole+"&status=all", lead.membershipID)
	check("holders of a role, active", "role="+execRole, e1.membershipID)
	check("no manager, every status", "manager=none&status=all", owner.MembershipID, lead.membershipID)

	// the flag: a deactivation moves the reports to the team lead (ADR 0077), so the state "reports
	// to an inactive manager" is what a hand-over leaves when a report cannot move. Name a receiver
	// who is no more senior than the reports: the call is accepted, each report is skipped and stays.
	// the receiver's role is named, not left to createMember's default (LVR-M18): as senior as the reports
	peer := f.createMember(t, owner, "peer")
	f.assignRole(t, owner.AccessToken, peer.membershipID, execRole)
	dec := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+lead.membershipID+"/deactivate", owner.AccessToken, ports.DeactivateUserRequest{
		Reason:   "left",
		Handover: &ports.HandoverRequestDto{ReportsToMembershipID: peer.membershipID},
	})
	var gone ports.UserDto
	if dec.status != http.StatusOK || json.Unmarshal(dec.body, &gone) != nil || gone.Handover == nil {
		t.Fatalf("deactivate lead: %d %s", dec.status, dec.body)
	}
	if h := gone.Handover.Reports; h.Moved != 0 || h.Skipped != 2 {
		t.Fatalf("the reports of the leaver: %+v, want both skipped (the receiver is no more senior)", h)
	}
	check("reports to an inactive manager", "manager=inactive", e1.membershipID)
	check("reports to an inactive manager, every status", "manager=inactive&status=all", e1.membershipID, e2.membershipID)
	check("a member of nowhere matches nobody", "reports_to=00000000-0000-7000-8000-00000000dead")

	// the inactive leaver's row carries its hand-over, the Team "Work waiting" source
	r := f.authedJSON(t, http.MethodGet, "/api/v1/users?status=inactive&page_size=200", owner.AccessToken, nil)
	var inactive ports.ListUsersResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &inactive) != nil {
		t.Fatalf("list inactive: %d %s", r.status, r.body)
	}
	for _, u := range inactive.Users {
		if u.MembershipID == lead.membershipID && (u.Handover == nil || u.Handover.ID != gone.Handover.ID) {
			t.Errorf("the leaver's list row carries %+v, want the hand-over %s", u.Handover, gone.Handover.ID)
		}
	}

	for _, q := range []string{"reports_to=nope", "role=nope", "manager=sideways"} {
		if _, r := list(q); r.status != http.StatusBadRequest || errCodeOf(r) != "invalid_filter" {
			t.Errorf("?%s: %d %s, want 400 invalid_filter", q, r.status, r.body)
		}
	}
	if _, r := list("status=sideways"); r.status != http.StatusBadRequest || errCodeOf(r) != "invalid_status_filter" {
		t.Errorf("bad status: %d %s, want 400 invalid_status_filter (unchanged)", r.status, r.body)
	}
}

func TestE2E_MemberNames_ResolveForGoodWithNothingElse(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "names")
	elsewhere := f.registerAndLogin(t, "names2")
	execRole := f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	leaver := f.createMember(t, owner, "leaver")
	exec := f.createMember(t, owner, "exec")
	f.assignRole(t, owner.AccessToken, exec.membershipID, execRole)
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.membershipID+"/deactivate", owner.AccessToken, ports.DeactivateUserRequest{Reason: "left"}); r.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}
	execTok := f.loginToken(t, exec.email, exec.password) // a Sales Executive: no users.view, but reads leads

	names := func(tok, ids string) (ports.MemberNamesResponse, httpResp) {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/users/names?ids="+ids, tok, nil)
		var out ports.MemberNamesResponse
		if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("decode: %s", r.body)
		}
		return out, r
	}
	unknown := "00000000-0000-7000-8000-00000000dead"
	got, r := names(execTok, strings.Join([]string{leaver.membershipID, unknown, elsewhere.MembershipID, exec.membershipID, leaver.membershipID}, ","))
	if r.status != http.StatusOK || len(got.Names) != 2 {
		t.Fatalf("names: %d %s, want the two members of this company, once each", r.status, r.body)
	}
	if got.Names[0].ID != leaver.membershipID || got.Names[0].Status != "left" || got.Names[0].DisplayName != "leaver Member" {
		t.Errorf("the leaver = %+v, want a member who left named \"leaver Member\"", got.Names[0])
	}
	if got.Names[1].ID != exec.membershipID || got.Names[1].Status != "active" {
		t.Errorf("the executive = %+v, want an active member", got.Names[1])
	}
	// nothing but id, display_name and status
	var raw struct {
		Names []map[string]any `json:"names"`
	}
	if err := json.Unmarshal(r.body, &raw); err != nil {
		t.Fatal(err)
	}
	for _, n := range raw.Names {
		keys := make([]string, 0, len(n))
		for k := range n {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, []string{"display_name", "id", "status"}) {
			t.Errorf("a name carries %v, want exactly id, display_name, status", keys)
		}
	}
	// the other company's member is named only there
	if other, r := names(elsewhere.AccessToken, elsewhere.MembershipID+","+leaver.membershipID); r.status != http.StatusOK || len(other.Names) != 1 || other.Names[0].ID != elsewhere.MembershipID {
		t.Errorf("another company's call: %d %s, want only its own member", r.status, r.body)
	}

	many := make([]string, 0, 101)
	for i := range 101 {
		many = append(many, fmt.Sprintf("00000000-0000-7000-8000-%012d", i+1))
	}
	for name, tc := range map[string]struct {
		ids, code string
	}{
		"none":     {"", "ids_required"},
		"too many": {strings.Join(many, ","), "too_many_ids"},
		"not uuid": {leaver.membershipID + ",nope", "invalid_ids"},
	} {
		if _, r := names(execTok, tc.ids); r.status != http.StatusBadRequest || errCodeOf(r) != tc.code {
			t.Errorf("%s: %d %s, want 400 %s", name, r.status, r.body, tc.code)
		}
	}
	if _, r := names(execTok, strings.Join(many[:100], ",")); r.status != http.StatusOK {
		t.Errorf("exactly 100 ids: %d %s, want 200", r.status, r.body)
	}
}
