//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 5.1 / W5 end to end: GET /users/search offers only the members the caller may assign a
// lead to: a Team Lead their own team (the same reach as their leads), the Owner everyone active,
// and never a member who has left.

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

// Review G4 final web I-2: the picker has a purpose. An Accounts Manager may hand tasks over (they
// hold tasks.work_items.reassign) but never leads (no crm.leads.assign): ?for=tasks answers with
// the members they may assign TASKS to (their team, by the Tasks scope), the default lead picker stays
// refused, and a caller who holds neither is refused for both.
func TestHTTP_MemberPicker_ForTasksIsGatedByTheTaskReassignPermission(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "pickertask")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }

	boss := f.CreateMember(t, owner, "pkt-boss")
	f.AssignRole(t, owner.AccessToken, boss.MembershipID, roleID(role.SystemRoles.Tenant.AccountsManager))
	mate := f.CreateMember(t, owner, "pkt-mate")
	stranger := f.CreateMember(t, owner, "pkt-stranger")
	for _, m := range []hosttest.CreatedMember{mate, stranger} {
		f.AssignRole(t, owner.AccessToken, m.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	}
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+mate.MembershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: boss.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("link: %d %s", r.Status, r.Body)
	}
	bossTok := f.LoginToken(t, boss.Email, boss.Password)
	mateTok := f.LoginToken(t, mate.Email, mate.Password)

	search := func(tok, purpose string) (int, []string) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/search?q=pkt&limit=20"+purpose, tok, nil)
		var out ports.SearchMembersResponse
		if r.Status == http.StatusOK && json.Unmarshal(r.Body, &out) != nil {
			t.Fatalf("search: %d %s", r.Status, r.Body)
		}
		ids := make([]string, 0, len(out.Members))
		for _, m := range out.Members {
			ids = append(ids, m.MembershipID)
		}
		slices.Sort(ids)
		return r.Status, ids
	}
	want := []string{boss.MembershipID, mate.MembershipID}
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

func TestHTTP_MemberPicker_OffersOnlyWhoTheCallerMayAssignTo(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "pickreach")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }

	lead := f.CreateMember(t, owner, "pkr-lead")
	f.AssignRole(t, owner.AccessToken, lead.MembershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	mate := f.CreateMember(t, owner, "pkr-mate")
	gone := f.CreateMember(t, owner, "pkr-gone")
	stranger := f.CreateMember(t, owner, "pkr-stranger")
	for _, m := range []hosttest.CreatedMember{mate, gone, stranger} {
		f.AssignRole(t, owner.AccessToken, m.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	}
	for _, m := range []hosttest.CreatedMember{mate, gone} {
		if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+m.MembershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: lead.MembershipID}); r.Status != http.StatusOK {
			t.Fatalf("link: %d %s", r.Status, r.Body)
		}
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+gone.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}
	leadTok := f.LoginToken(t, lead.Email, lead.Password)

	search := func(tok string) []string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/search?q=pkr&limit=20", tok, nil)
		var out ports.SearchMembersResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil {
			t.Fatalf("search: %d %s", r.Status, r.Body)
		}
		ids := make([]string, 0, len(out.Members))
		for _, m := range out.Members {
			ids = append(ids, m.MembershipID)
		}
		slices.Sort(ids)
		return ids
	}
	sorted := func(ids ...string) []string { slices.Sort(ids); return ids }

	if got, want := search(leadTok), sorted(lead.MembershipID, mate.MembershipID); !slices.Equal(got, want) {
		t.Errorf("a Team Lead is offered %v, want their team and themself, not the stranger or the leaver: %v", got, want)
	}
	if got, want := search(owner.AccessToken), sorted(lead.MembershipID, mate.MembershipID, stranger.MembershipID); !slices.Equal(got, want) {
		t.Errorf("the Owner is offered %v, want every active member: %v", got, want)
	}
}
