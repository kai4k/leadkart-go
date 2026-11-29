//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Sales targets over HTTP: who may set whose target, the tree the board shows each caller, the
// versions, the lock on a past month and the answer of a write (the board of that month).

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

func TestE2E_SalesTargets_TheTreeTheVersionsAndTheRules(t *testing.T) {
	now := time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)
	f := newE2EFixtureAt(t, func() time.Time { return now })
	owner := f.registerAndLogin(t, "targets")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }

	manager := f.createMember(t, owner, "manager")
	f.assignRole(t, owner.AccessToken, manager.membershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	rep := f.createMember(t, owner, "rep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	peer := f.createMember(t, owner, "peer")
	f.assignRole(t, owner.AccessToken, peer.membershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+rep.membershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: manager.membershipID}); r.status != http.StatusOK {
		t.Fatalf("rep -> manager: %d %s", r.status, r.body)
	}
	managerTok := f.loginToken(t, manager.email, manager.password)
	repTok := f.loginToken(t, rep.email, rep.password)

	put := func(tok, period string, body ordersports.SetSalesTargetsRequest) (int, ordersports.SalesTargetsResponse, string) {
		r := f.authedJSON(t, http.MethodPut, "/api/v1/sales-targets/"+period, tok, body)
		var out ordersports.SalesTargetsResponse
		if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("decode board: %s", r.body)
		}
		return r.status, out, string(r.body)
	}
	get := func(tok, query string) (int, ordersports.SalesTargetsResponse) {
		r := f.authedJSON(t, http.MethodGet, "/api/v1/sales-targets"+query, tok, nil)
		var out ordersports.SalesTargetsResponse
		if r.status == http.StatusOK && json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("decode board: %s", r.body)
		}
		return r.status, out
	}
	val := func(v int64) *int64 { return &v }

	// the manager sets their rep's November target; the answer is the board of that month
	status, board, body := put(managerTok, "2026-11", ordersports.SetSalesTargetsRequest{Plans: []ordersports.SetSalesTargetPlan{{MembershipID: rep.membershipID, ValuePaise: val(650000)}}})
	if status != http.StatusOK || board.Basis != "billed" {
		t.Fatalf("manager sets the rep's target: %d %s", status, body)
	}
	byID := map[string]ordersports.SalesTargetNodeDto{}
	for _, n := range board.Nodes {
		byID[n.MembershipID] = n
	}
	if len(board.Nodes) != 2 || board.Nodes[0].MembershipID != manager.membershipID || board.Nodes[1].Depth != 1 {
		t.Fatalf("the manager's tree is the manager, then the rep: %s", body)
	}
	if n := byID[rep.membershipID]; n.TargetPaise == nil || *n.TargetPaise != 650000 || n.Version != 1 {
		t.Errorf("rep node = %+v", n)
	}
	if n := byID[manager.membershipID]; n.TeamTargetPaise == nil || *n.TeamTargetPaise != 650000 || n.TargetPaise != nil {
		t.Errorf("the manager's team target is the sum of the reports: %+v", n)
	}

	// never your own, never outside your team
	if s, _, b := put(managerTok, "2026-11", ordersports.SetSalesTargetsRequest{Plans: []ordersports.SetSalesTargetPlan{{MembershipID: manager.membershipID, ValuePaise: val(1)}}}); s != http.StatusForbidden {
		t.Errorf("own target: %d %s, want 403", s, b)
	}
	if s, _, b := put(managerTok, "2026-11", ordersports.SetSalesTargetsRequest{Plans: []ordersports.SetSalesTargetPlan{{MembershipID: peer.membershipID, ValuePaise: val(1)}}}); s != http.StatusUnprocessableEntity {
		t.Errorf("outside the team: %d %s, want 422 member_not_eligible", s, b)
	}
	// a rep holds no targets.manage
	if s, _, b := put(repTok, "2026-11", ordersports.SetSalesTargetsRequest{Plans: []ordersports.SetSalesTargetPlan{{MembershipID: rep.membershipID, ValuePaise: val(9)}}}); s != http.StatusForbidden {
		t.Errorf("rep sets targets: %d %s, want 403", s, b)
	}

	// a stale version is a conflict that names the member and the stored version
	r := f.authedJSON(t, http.MethodPut, "/api/v1/sales-targets/2026-11", managerTok,
		ordersports.SetSalesTargetsRequest{Plans: []ordersports.SetSalesTargetPlan{{MembershipID: rep.membershipID, ValuePaise: val(700000), ExpectedVersion: 0}}})
	var conflict struct {
		Error          string `json:"error"`
		MembershipID   string `json:"membership_id"`
		CurrentVersion int    `json:"current_version"`
	}
	if r.status != http.StatusConflict || json.Unmarshal(r.body, &conflict) != nil || conflict.Error != "target_version_conflict" ||
		conflict.MembershipID != rep.membershipID || conflict.CurrentVersion != 1 {
		t.Errorf("stale version: %d %s", r.status, r.body)
	}

	// a past month is locked for a manager; the owner needs a reason
	if s, _, b := put(managerTok, "2026-10", ordersports.SetSalesTargetsRequest{Plans: []ordersports.SetSalesTargetPlan{{MembershipID: rep.membershipID, ValuePaise: val(1)}}}); s != http.StatusUnprocessableEntity {
		t.Errorf("past month, manager: %d %s, want 422 period_locked", s, b)
	}
	if s, _, b := put(owner.AccessToken, "2026-10", ordersports.SetSalesTargetsRequest{Plans: []ordersports.SetSalesTargetPlan{{MembershipID: rep.membershipID, ValuePaise: val(1)}}}); s != http.StatusUnprocessableEntity {
		t.Errorf("past month, owner without a reason: %d %s, want 422 reason_required", s, b)
	}
	if s, _, b := put(owner.AccessToken, "2026-10", ordersports.SetSalesTargetsRequest{Reason: "October correction", Plans: []ordersports.SetSalesTargetPlan{{MembershipID: rep.membershipID, ValuePaise: val(500000)}}}); s != http.StatusOK {
		t.Errorf("past month, owner with a reason: %d %s, want 200", s, b)
	}

	// who sees what: the rep sees their own node only, the owner everyone, a range sums its months
	if s, b := get(repTok, "?from=2026-11&to=2026-11"); s != http.StatusOK || len(b.Nodes) != 1 || b.Nodes[0].MembershipID != rep.membershipID {
		t.Errorf("rep's board: %d %+v", s, b.Nodes)
	}
	if s, b := get(owner.AccessToken, "?from=2026-10&to=2026-11"); s != http.StatusOK || len(b.Nodes) < 3 {
		t.Errorf("owner's board: %d %+v", s, b.Nodes)
	} else {
		for _, n := range b.Nodes {
			if n.MembershipID == rep.membershipID && (n.TargetPaise == nil || *n.TargetPaise != 1150000) {
				t.Errorf("a range adds its months: %+v", n)
			}
		}
	}
	if s, _ := get(repTok, "?from=2026-13&to=2026-14"); s != http.StatusBadRequest {
		t.Errorf("bad period: %d, want 400", s)
	}

	// clearing keeps the plan; the history keeps every version
	if s, _, b := put(managerTok, "2026-11", ordersports.SetSalesTargetsRequest{Plans: []ordersports.SetSalesTargetPlan{{MembershipID: rep.membershipID, ExpectedVersion: 1}}}); s != http.StatusOK {
		t.Fatalf("clear: %d %s", s, b)
	}
	hr := f.authedJSON(t, http.MethodGet, "/api/v1/sales-targets/"+rep.membershipID+"/2026-11/history", managerTok, nil)
	var hist ordersports.SalesTargetHistoryResponse
	if hr.status != http.StatusOK || json.Unmarshal(hr.body, &hist) != nil || len(hist.Versions) != 2 || hist.Versions[0].ValuePaise != nil || hist.Versions[1].ValuePaise == nil {
		t.Errorf("history: %d %s", hr.status, hr.body)
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/sales-targets/"+peer.membershipID+"/2026-11/history", managerTok, nil); r.status != http.StatusNotFound {
		t.Errorf("a member outside the scope: %d, want 404", r.status)
	}
}
