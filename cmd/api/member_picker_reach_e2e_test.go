//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 5.1 / W5 end to end: GET /users/search offers only the members the caller may assign a
// lead to: a Team Lead their own team (the same reach as their leads), the Owner everyone active,
// and never a member who has left.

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

// Review G4 final web I-2: the picker has a purpose. An Accounts Manager may hand tasks over (they
// hold tasks.work_items.reassign) but never leads (no crm.leads.assign): ?for=tasks answers with
// the members they may assign TASKS to (their team, by the Tasks scope), the default lead picker stays
// refused, and a caller who holds neither is refused for both.
func TestE2E_MemberPicker_ForTasksIsGatedByTheTaskReassignPermission(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "pickertask")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }

	boss := f.createMember(t, owner, "pkt-boss")
	f.assignRole(t, owner.AccessToken, boss.membershipID, roleID(role.SystemRoles.Tenant.AccountsManager))
	mate := f.createMember(t, owner, "pkt-mate")
	stranger := f.createMember(t, owner, "pkt-stranger")
	for _, m := range []createdMember{mate, stranger} {
		f.assignRole(t, owner.AccessToken, m.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	}
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+mate.membershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: boss.membershipID}); r.status != http.StatusOK {
		t.Fatalf("link: %d %s", r.status, r.body)
	}
	bossTok := f.loginToken(t, boss.email, boss.password)
	mateTok := f.loginToken(t, mate.email, mate.password)

	search := func(tok, purpose string) (int, []string) {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/users/search?q=pkt&limit=20"+purpose, tok, nil)
		var out ports.SearchMembersResponse
		if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("search: %d %s", r.status, r.body)
		}
		ids := make([]string, 0, len(out.Members))
		for _, m := range out.Members {
			ids = append(ids, m.MembershipID)
		}
		slices.Sort(ids)
		return r.status, ids
	}
	want := []string{boss.membershipID, mate.membershipID}
	slices.Sort(want)
	if status, got := search(bossTok, "&for=tasks"); status != http.StatusOK || !slices.Equal(got, want) {
		t.Errorf("for=tasks, Accounts Manager: %d %v, want 200 and their team %v, not the stranger", status, got, want)
	}
	if status, _ := search(bossTok, ""); status != http.StatusForbidden {
		t.Errorf("the default lead picker for a caller without crm.leads.assign: %d, want 403", status)
	}
	if status, _ := search(bossTok, "&for=leads"); status != http.StatusForbidden {
		t.Errorf("for=leads without crm.leads.assign: %d, want 403", status)
	}
	if status, _ := search(bossTok, "&for=orders"); status != http.StatusBadRequest {
		t.Errorf("an unknown purpose: %d, want 400", status)
	}
	if status, _ := search(mateTok, "&for=tasks"); status != http.StatusForbidden {
		t.Errorf("for=tasks without tasks.work_items.reassign: %d, want 403", status)
	}
	if status, ids := search(owner.AccessToken, "&for=tasks"); status != http.StatusOK || len(ids) != 3 {
		t.Errorf("the Owner for=tasks: %d %v, want every active member", status, ids)
	}
}

func TestE2E_MemberPicker_OffersOnlyWhoTheCallerMayAssignTo(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "pickreach")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }

	lead := f.createMember(t, owner, "pkr-lead")
	f.assignRole(t, owner.AccessToken, lead.membershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	mate := f.createMember(t, owner, "pkr-mate")
	gone := f.createMember(t, owner, "pkr-gone")
	stranger := f.createMember(t, owner, "pkr-stranger")
	for _, m := range []createdMember{mate, gone, stranger} {
		f.assignRole(t, owner.AccessToken, m.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	}
	for _, m := range []createdMember{mate, gone} {
		if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+m.membershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: lead.membershipID}); r.status != http.StatusOK {
			t.Fatalf("link: %d %s", r.status, r.body)
		}
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+gone.membershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}
	leadTok := f.loginToken(t, lead.email, lead.password)

	search := func(tok string) []string {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/users/search?q=pkr&limit=20", tok, nil)
		var out ports.SearchMembersResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("search: %d %s", r.status, r.body)
		}
		ids := make([]string, 0, len(out.Members))
		for _, m := range out.Members {
			ids = append(ids, m.MembershipID)
		}
		slices.Sort(ids)
		return ids
	}
	sorted := func(ids ...string) []string { slices.Sort(ids); return ids }

	if got, want := search(leadTok), sorted(lead.membershipID, mate.membershipID); !slices.Equal(got, want) {
		t.Errorf("a Team Lead is offered %v, want their team and themself, not the stranger or the leaver: %v", got, want)
	}
	if got, want := search(owner.AccessToken), sorted(lead.membershipID, mate.membershipID, stranger.membershipID); !slices.Equal(got, want) {
		t.Errorf("the Owner is offered %v, want every active member: %v", got, want)
	}
}
