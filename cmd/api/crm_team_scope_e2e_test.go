//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0075 for CRM leads: no scope permission = the leads assigned to the caller;
// crm.leads.read_team = their own plus everyone under them in the reporting
// hierarchy; crm.leads.read_all = the whole company. A lead outside the scope is a
// 404 on the detail, absent from the list, and a ?assignee probe outside it is a 403.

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

func TestE2E_CrmLeads_TeamScopeFollowsPermissions(t *testing.T) {
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "crmscope")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }

	team := f.createMember(t, owner, "teamlead")
	f.assignRole(t, owner.AccessToken, team.membershipID, roleID(role.SystemRoles.Tenant.TeamLead))
	report := f.createMember(t, owner, "report")
	f.assignRole(t, owner.AccessToken, report.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	peer := f.createMember(t, owner, "peer")
	f.assignRole(t, owner.AccessToken, peer.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	manager := f.createMember(t, owner, "manager")
	f.assignRole(t, owner.AccessToken, manager.membershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+report.membershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: team.membershipID}); r.status != http.StatusOK {
		t.Fatalf("report -> team lead: %d %s", r.status, r.body)
	}
	toks := map[string]string{
		"team":    f.loginToken(t, team.email, team.password),
		"report":  f.loginToken(t, report.email, report.password),
		"peer":    f.loginToken(t, peer.email, peer.password),
		"manager": f.loginToken(t, manager.email, manager.password),
	}
	lead := map[string]string{
		"team":   f.seedLeadAssignedTo(t, owner.TenantID, team.membershipID),
		"report": f.seedLeadAssignedTo(t, owner.TenantID, report.membershipID),
		"peer":   f.seedLeadAssignedTo(t, owner.TenantID, peer.membershipID),
	}
	member := map[string]string{"team": team.membershipID, "report": report.membershipID, "peer": peer.membershipID}

	listed := func(tok string) []string {
		r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads", tok, nil)
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
			t.Fatalf("list leads: %d %s", r.status, r.body)
		}
		out := make([]string, 0, len(page.Items))
		for _, it := range page.Items {
			out = append(out, it.ID)
		}
		slices.Sort(out)
		return out
	}
	sorted := func(who ...string) []string {
		out := make([]string, 0, len(who))
		for _, w := range who {
			out = append(out, lead[w])
		}
		slices.Sort(out)
		return out
	}

	cases := []struct {
		name    string
		tok     string
		visible []string
		hidden  []string
	}{
		{"own: a sales executive sees only their lead", toks["report"], []string{"report"}, []string{"team", "peer"}},
		{"own: a peer sees only theirs", toks["peer"], []string{"peer"}, []string{"team", "report"}},
		{"team: a team lead sees theirs and their report's, not a peer's", toks["team"], []string{"team", "report"}, []string{"peer"}},
		{"all: a sales manager (read_all) sees the whole company", toks["manager"], []string{"team", "report", "peer"}, nil},
		{"all: the owner sees the whole company", owner.AccessToken, []string{"team", "report", "peer"}, nil},
	}
	for _, tc := range cases {
		if got, want := listed(tc.tok), sorted(tc.visible...); !slices.Equal(got, want) {
			t.Errorf("%s: list = %v, want %v", tc.name, got, want)
		}
		for _, w := range tc.visible {
			if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+lead[w], tc.tok, nil); r.status != http.StatusOK {
				t.Errorf("%s: GET in-scope lead: %d %s, want 200", tc.name, r.status, r.body)
			}
		}
		for _, w := range tc.hidden {
			if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+lead[w], tc.tok, nil); r.status != http.StatusNotFound {
				t.Errorf("%s: GET out-of-scope lead: %d %s, want 404", tc.name, r.status, r.body)
			}
			if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads?assignee="+member[w], tc.tok, nil); r.status != http.StatusForbidden {
				t.Errorf("%s: ?assignee=out-of-scope member: %d %s, want 403", tc.name, r.status, r.body)
			}
		}
	}
	// the team lead may filter on a report
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads?assignee="+report.membershipID, toks["team"], nil); r.status != http.StatusOK {
		t.Errorf("team lead ?assignee=report: %d %s, want 200", r.status, r.body)
	}
}
