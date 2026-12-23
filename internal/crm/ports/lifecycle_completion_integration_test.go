//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// The leaver rule, completed (ADR 0076 section 5.3, L6): "leads get reassigned by the team lead;
// anything that person has done till date should be audited and visible even after they have left".
// On the wired stack: a lead's assignment history and call log follow the lead's scope and keep the
// leaver on the rows; a leaver's open tasks are summarised and moved in one call, with the same
// answer order as the CRM transfer.

package ports_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"
)

func TestHTTP_LeaverHistoryStaysVisibleAndTasksHandOver(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "lifecycle")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	mk := func(name, roleName string) (hosttest.CreatedMember, string) {
		m := f.CreateMember(t, owner, name)
		f.AssignRole(t, owner.AccessToken, m.MembershipID, roleID(roleName))
		return m, f.LoginToken(t, m.Email, m.Password)
	}
	lead, leadTok := mk("lead", role.SystemRoles.Tenant.TeamLead)
	rep, repTok := mk("rep", role.SystemRoles.Tenant.SalesExecutive)
	buddy, _ := mk("buddy", role.SystemRoles.Tenant.SalesExecutive)
	_, strangerTok := mk("stranger", role.SystemRoles.Tenant.SalesExecutive)
	for _, m := range []hosttest.CreatedMember{rep, buddy} {
		if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+m.MembershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: lead.MembershipID}); r.Status != http.StatusOK {
			t.Fatalf("report link: %d %s", r.Status, r.Body)
		}
	}

	// ---- the lead's history: the rep works it, the team lead moves it, the rep leaves ----
	leadID := f.SeedCrmLead(t, owner.TenantID, rep.MembershipID, "new")
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads/"+leadID+"/calls", repTok, crmports.LogCallRequest{Outcome: "connected", Notes: "spoke to the owner"}); r.Status != http.StatusCreated {
		t.Fatalf("rep logs a call: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/crm/leads/"+leadID+"/assign", leadTok, crmports.AssignLeadRequest{AssigneeMembershipID: buddy.MembershipID, Reason: "rep is leaving"}); r.Status != http.StatusOK {
		t.Fatalf("team lead reassigns: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+rep.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left the company"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.Status, r.Body)
	}

	assignments := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+leadID+"/assignments", leadTok, nil)
	var hist crmports.ListLeadAssignmentsResponse
	if assignments.Status != http.StatusOK || json.Unmarshal(assignments.Body, &hist) != nil || len(hist.Items) != 1 {
		t.Fatalf("assignments: %d %s, want the one reassignment", assignments.Status, assignments.Body)
	}
	if it := hist.Items[0]; it.PreviousAssignee != rep.MembershipID || it.Assignee != buddy.MembershipID || it.AssignedBy != lead.MembershipID || it.Reason != "rep is leaving" {
		t.Errorf("the reassignment row = %+v, want rep -> buddy by the team lead with the reason", it)
	}
	callsResp := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+leadID+"/calls", leadTok, nil)
	var calls crmports.ListLeadCallsResponse
	if callsResp.Status != http.StatusOK || json.Unmarshal(callsResp.Body, &calls) != nil || len(calls.Items) != 1 || calls.Items[0].LoggedBy != rep.MembershipID || calls.Items[0].Outcome != "connected" {
		t.Errorf("calls: %d %s, want the leaver's call, still readable after they left", callsResp.Status, callsResp.Body)
	}
	// the lead's scope decides: a stranger gets 404 like a missing lead (the rep who left is deactivated, so their token is refused before any scope check)
	for _, probe := range []struct{ who, tok string }{{"stranger", strangerTok}} {
		for _, tail := range []string{"/assignments", "/calls"} {
			if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+leadID+tail, probe.tok, nil); r.Status != http.StatusNotFound {
				t.Errorf("%s reading %s: %d, want 404", probe.who, tail, r.Status)
			}
		}
	}
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+leadID+"/assignments?page_size=1&cursor=!!!", leadTok, nil); r.Status != http.StatusBadRequest {
		t.Errorf("a bad cursor: %d, want 400", r.Status)
	}

	// ---- the leaver's open tasks: summary, then one call moves them ----
	newTask := func(assignee string) string {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, "/api/v1/tasks/work-items", owner.AccessToken, tasksports.CreateWorkItemRequest{
			Type: "follow_up", Title: "Call the chemist", AssignedToMembershipID: assignee, DueAt: time.Now().Add(48 * time.Hour)})
		var c tasksports.CreateWorkItemResponse
		if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &c) != nil {
			t.Fatalf("create task: %d %s", r.Status, r.Body)
		}
		return c.WorkItemID
	}
	// a task can only be created for an active member, so buddy takes two and leaves afterwards
	taskA, taskB := newTask(buddy.MembershipID), newTask(buddy.MembershipID)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+buddy.MembershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left the company"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate buddy: %d %s", r.Status, r.Body)
	}
	mate, _ := mk("mate", role.SystemRoles.Tenant.SalesExecutive)
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+mate.MembershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: lead.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("mate -> lead: %d %s", r.Status, r.Body)
	}

	sumPath := "/api/v1/tasks/work-items/handover-summary?assignee=" + buddy.MembershipID
	sumResp := f.AuthedJSON(t, http.MethodGet, sumPath, leadTok, nil)
	var sum tasksports.HandoverSummaryResponse
	if sumResp.Status != http.StatusOK || json.Unmarshal(sumResp.Body, &sum) != nil || sum.Open != 2 || sum.OpenByState["pending"] != 2 {
		t.Errorf("tasks handover summary: %d %s, want the leaver's 2 pending tasks", sumResp.Status, sumResp.Body)
	}
	if r := f.AuthedJSON(t, http.MethodGet, sumPath, strangerTok, nil); r.Status != http.StatusForbidden {
		t.Errorf("summary of a member outside the stranger's scope: %d, want 403", r.Status)
	}

	bulk := func(tok string, req tasksports.BulkReassignWorkItemsRequest) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, "/api/v1/tasks/work-items/bulk-reassign", tok, req)
	}
	if r := bulk(leadTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: mate.MembershipID, FromAssigneeMembershipID: buddy.MembershipID}); r.Status != http.StatusUnprocessableEntity {
		t.Errorf("no reason: %d %s, want 422", r.Status, r.Body)
	}
	if r := bulk(leadTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: buddy.MembershipID, Reason: "r", FromAssigneeMembershipID: buddy.MembershipID}); r.Status != http.StatusUnprocessableEntity {
		t.Errorf("transfer to the leaver: %d %s, want 422", r.Status, r.Body)
	}
	if r := bulk(leadTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: mate.MembershipID, Reason: "r"}); r.Status != http.StatusBadRequest {
		t.Errorf("no selection: %d %s, want 400", r.Status, r.Body)
	}
	if r := bulk(strangerTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: mate.MembershipID, Reason: "r", FromAssigneeMembershipID: buddy.MembershipID}); r.Status != http.StatusForbidden {
		t.Errorf("a caller without the reassign permission: %d %s, want 403", r.Status, r.Body)
	}
	r := bulk(leadTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: mate.MembershipID, Reason: "left the company", FromAssigneeMembershipID: buddy.MembershipID})
	var out tasksports.BulkReassignWorkItemsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil || out.Assigned != 2 || out.Remaining != 0 || out.BatchID == "" {
		t.Fatalf("bulk reassign: %d %s, want 2 moved", r.Status, r.Body)
	}
	listed := f.AuthedJSON(t, http.MethodGet, "/api/v1/tasks/work-items?assignee="+mate.MembershipID, owner.AccessToken, nil)
	var page tasksports.ListWorkItemsResponse
	if listed.Status != http.StatusOK || json.Unmarshal(listed.Body, &page) != nil {
		t.Fatalf("list: %d %s", listed.Status, listed.Body)
	}
	got := make([]string, 0, len(page.Items))
	for _, it := range page.Items {
		got = append(got, it.ID)
	}
	slices.Sort(got)
	want := []string{taskA, taskB}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the new owner lists %v, want the two moved tasks %v", got, want)
	}
	// a second call finds nothing left: the transfer is repeatable
	r = bulk(leadTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: mate.MembershipID, Reason: "again", FromAssigneeMembershipID: buddy.MembershipID})
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil || out.Assigned != 0 {
		t.Errorf("repeat call: %d %s, want 0 moved", r.Status, r.Body)
	}
}
