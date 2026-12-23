//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 5.1 / V11 end to end: the users list narrows by direct reports, manager state and role
// (the leaver screen's "reports to an inactive manager" flag); and names resolve for attribution,
// inactive members included, with nothing but id, display name and status, and never another
// company's members.

package ports_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_UsersList_FiltersForTheLeaverScreen(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "dirfilt")
	teamLeadRole := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead)
	execRole := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)

	lead := f.CreateMember(t, owner, "lead")
	f.AssignRole(t, owner.AccessToken, lead.MembershipID, teamLeadRole)
	e1 := f.CreateMember(t, owner, "e1")
	e2 := f.CreateMember(t, owner, "e2")
	for _, e := range []hosttest.CreatedMember{e1, e2} {
		f.AssignRole(t, owner.AccessToken, e.MembershipID, execRole)
		if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+e.MembershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: lead.MembershipID}); r.Status != http.StatusOK {
			t.Fatalf("link: %d %s", r.Status, r.Body)
		}
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+e2.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate e2: %d %s", r.Status, r.Body)
	}

	list := func(query string) ([]string, hosttest.HttpResp) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users?page_size=200&"+query, owner.AccessToken, nil)
		var l ports.ListUsersResponse
		if r.Status == http.StatusOK && json.Unmarshal(r.Body, &l) != nil {
			t.Fatalf("decode: %s", r.Body)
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
		if r.Status != http.StatusOK || !slices.Equal(got, sorted(want...)) {
			t.Errorf("%s (?%s): %d %v, want %v", name, query, r.Status, got, sorted(want...))
		}
	}

	check("a leaver's reports: any status unless one is named", "reports_to="+lead.MembershipID, e1.MembershipID, e2.MembershipID)
	check("direct reports, active only", "reports_to="+lead.MembershipID+"&status=active", e1.MembershipID)
	check("direct reports, left only", "reports_to="+lead.MembershipID+"&status=left", e2.MembershipID)
	check("holders of a role, every status", "role="+teamLeadRole+"&status=all", lead.MembershipID)
	check("holders of a role, active", "role="+execRole, e1.MembershipID)
	check("no manager, every status", "manager=none&status=all", owner.MembershipID, lead.MembershipID)

	// the flag: a deactivation moves the reports to the team lead (ADR 0077), so the state "reports
	// to an inactive manager" is what a hand-over leaves when a report cannot move. Name a receiver
	// who is no more senior than the reports: the call is accepted, each report is skipped and stays.
	// the receiver's role is named, not left to createMember's default (LVR-M18): as senior as the reports
	peer := f.CreateMember(t, owner, "peer")
	f.AssignRole(t, owner.AccessToken, peer.MembershipID, execRole)
	dec := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+lead.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{
		Reason:   "left",
		Handover: &ports.HandoverRequestDto{ReportsToMembershipID: peer.MembershipID},
	})
	var gone ports.UserDto
	if dec.Status != http.StatusOK || json.Unmarshal(dec.Body, &gone) != nil || gone.Handover == nil {
		t.Fatalf("deactivate lead: %d %s", dec.Status, dec.Body)
	}
	if h := gone.Handover.Reports; h.Moved != 0 || h.Skipped != 2 {
		t.Fatalf("the reports of the leaver: %+v, want both skipped (the receiver is no more senior)", h)
	}
	check("reports to a manager who left", "manager=left", e1.MembershipID)
	check("reports to a manager who left, every status", "manager=left&status=all", e1.MembershipID, e2.MembershipID)
	check("a member of nowhere matches nobody", "reports_to=00000000-0000-7000-8000-00000000dead")

	// the leaver's row carries its hand-over, the Team "Work waiting" source
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users?status=left&page_size=200", owner.AccessToken, nil)
	var left ports.ListUsersResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &left) != nil {
		t.Fatalf("list left: %d %s", r.Status, r.Body)
	}
	for _, u := range left.Users {
		if u.MembershipID == lead.MembershipID && (u.Handover == nil || u.Handover.ID != gone.Handover.ID) {
			t.Errorf("the leaver's list row carries %+v, want the hand-over %s", u.Handover, gone.Handover.ID)
		}
	}

	for _, q := range []string{"reports_to=nope", "role=nope", "manager=sideways"} {
		if _, r := list(q); r.Status != http.StatusBadRequest || hosttest.ErrCodeOf(r) != "invalid_filter" {
			t.Errorf("?%s: %d %s, want 400 invalid_filter", q, r.Status, r.Body)
		}
	}
	if _, r := list("status=sideways"); r.Status != http.StatusBadRequest || hosttest.ErrCodeOf(r) != "invalid_status_filter" {
		t.Errorf("bad status: %d %s, want 400 invalid_status_filter (unchanged)", r.Status, r.Body)
	}
}

func TestHTTP_MemberNames_ResolveForGoodWithNothingElse(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "names")
	elsewhere := f.RegisterAndLogin(t, "names2")
	execRole := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	leaver := f.CreateMember(t, owner, "leaver")
	exec := f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, execRole)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+leaver.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}
	execTok := f.LoginToken(t, exec.Email, exec.Password) // a Sales Executive: no users.view, but reads leads

	names := func(tok, ids string) (ports.MemberNamesResponse, hosttest.HttpResp) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/names?ids="+ids, tok, nil)
		var out ports.MemberNamesResponse
		if r.Status == http.StatusOK && json.Unmarshal(r.Body, &out) != nil {
			t.Fatalf("decode: %s", r.Body)
		}
		return out, r
	}
	unknown := "00000000-0000-7000-8000-00000000dead"
	got, r := names(execTok, strings.Join([]string{leaver.MembershipID, unknown, elsewhere.MembershipID, exec.MembershipID, leaver.MembershipID}, ","))
	if r.Status != http.StatusOK || len(got.Names) != 2 {
		t.Fatalf("names: %d %s, want the two members of this company, once each", r.Status, r.Body)
	}
	if got.Names[0].ID != leaver.MembershipID || got.Names[0].Status != "left" || got.Names[0].DisplayName != leaver.DisplayName() {
		t.Errorf("the leaver = %+v, want a member who left named %q", got.Names[0], leaver.DisplayName())
	}
	if got.Names[1].ID != exec.MembershipID || got.Names[1].Status != "active" {
		t.Errorf("the executive = %+v, want an active member", got.Names[1])
	}
	// nothing but id, display_name and status
	var raw struct {
		Names []map[string]any `json:"names"`
	}
	if err := json.Unmarshal(r.Body, &raw); err != nil {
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
	if other, r := names(elsewhere.AccessToken, elsewhere.MembershipID+","+leaver.MembershipID); r.Status != http.StatusOK || len(other.Names) != 1 || other.Names[0].ID != elsewhere.MembershipID {
		t.Errorf("another company's call: %d %s, want only its own member", r.Status, r.Body)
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
		"not uuid": {leaver.MembershipID + ",nope", "invalid_ids"},
	} {
		if _, r := names(execTok, tc.ids); r.Status != http.StatusBadRequest || hosttest.ErrCodeOf(r) != tc.code {
			t.Errorf("%s: %d %s, want 400 %s", name, r.Status, r.Body, tc.code)
		}
	}
	if _, r := names(execTok, strings.Join(many[:100], ",")); r.Status != http.StatusOK {
		t.Errorf("exactly 100 ids: %d %s, want 200", r.Status, r.Body)
	}
}
