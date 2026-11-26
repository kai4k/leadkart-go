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

func TestE2E_MemberPicker_OffersOnlyWhoTheCallerMayAssignTo(t *testing.T) {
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
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+gone.membershipID+"/deactivate", owner.AccessToken, ports.DeactivateUserRequest{Reason: "left"}); r.status != http.StatusOK {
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
