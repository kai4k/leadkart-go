//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// The leaver rule, completed (ADR 0076 section 5.3, L6): "leads get reassigned by the team lead;
// anything that person has done till date should be audited and visible even after they have left".
// On the wired stack: a lead's assignment history and call log follow the lead's scope and keep the
// leaver on the rows; a leaver's open tasks are summarised and moved in one call, with the same
// answer order as the CRM transfer.

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"
)

func TestE2E_LeaverHistoryStaysVisibleAndTasksHandOver(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "lifecycle")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }
	mk := func(name, roleName string) (createdMember, string) {
		m := f.createMember(t, owner, name)
		f.assignRole(t, owner.AccessToken, m.membershipID, roleID(roleName))
		return m, f.loginToken(t, m.email, m.password)
	}
	lead, leadTok := mk("lead", role.SystemRoles.Tenant.TeamLead)
	rep, repTok := mk("rep", role.SystemRoles.Tenant.SalesExecutive)
	buddy, _ := mk("buddy", role.SystemRoles.Tenant.SalesExecutive)
	_, strangerTok := mk("stranger", role.SystemRoles.Tenant.SalesExecutive)
	for _, m := range []createdMember{rep, buddy} {
		if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+m.membershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: lead.membershipID}); r.status != http.StatusOK {
			t.Fatalf("report link: %d %s", r.status, r.body)
		}
	}

	// ---- the lead's history: the rep works it, the team lead moves it, the rep leaves ----
	leadID := f.seedCrmLead(t, owner.TenantID, rep.membershipID, "new")
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads/"+leadID+"/calls", repTok, crmports.LogCallRequest{Outcome: "connected", Notes: "spoke to the owner"}); r.status != http.StatusCreated {
		t.Fatalf("rep logs a call: %d %s", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads/"+leadID+"/assign", leadTok, crmports.AssignLeadRequest{AssigneeMembershipID: buddy.membershipID, Reason: "rep is leaving"}); r.status != http.StatusOK {
		t.Fatalf("team lead reassigns: %d %s", r.status, r.body)
	}
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+rep.membershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left the company"}); r.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}

	assignments := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+leadID+"/assignments", leadTok, nil)
	var hist crmports.ListLeadAssignmentsResponse
	if assignments.status != http.StatusOK || json.Unmarshal(assignments.body, &hist) != nil || len(hist.Items) != 1 {
		t.Fatalf("assignments: %d %s, want the one reassignment", assignments.status, assignments.body)
	}
	if it := hist.Items[0]; it.PreviousAssignee != rep.membershipID || it.Assignee != buddy.membershipID || it.AssignedBy != lead.membershipID || it.Reason != "rep is leaving" {
		t.Errorf("the reassignment row = %+v, want rep -> buddy by the team lead with the reason", it)
	}
	callsResp := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+leadID+"/calls", leadTok, nil)
	var calls crmports.ListLeadCallsResponse
	if callsResp.status != http.StatusOK || json.Unmarshal(callsResp.body, &calls) != nil || len(calls.Items) != 1 || calls.Items[0].LoggedBy != rep.membershipID || calls.Items[0].Outcome != "connected" {
		t.Errorf("calls: %d %s, want the leaver's call, still readable after they left", callsResp.status, callsResp.body)
	}
	// the lead's scope decides: a stranger gets 404 like a missing lead (the rep who left is deactivated, so their token is refused before any scope check)
	for _, probe := range []struct{ who, tok string }{{"stranger", strangerTok}} {
		for _, tail := range []string{"/assignments", "/calls"} {
			if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+leadID+tail, probe.tok, nil); r.status != http.StatusNotFound {
				t.Errorf("%s reading %s: %d, want 404", probe.who, tail, r.status)
			}
		}
	}
	if r := f.authedJSON(t, http.MethodGet, "/api/v1/crm/leads/"+leadID+"/assignments?page_size=1&cursor=!!!", leadTok, nil); r.status != http.StatusBadRequest {
		t.Errorf("a bad cursor: %d, want 400", r.status)
	}

	// ---- the leaver's open tasks: summary, then one call moves them ----
	newTask := func(assignee string) string {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/tasks/work-items", owner.AccessToken, tasksports.CreateWorkItemRequest{
			Type: "follow_up", Title: "Call the chemist", AssignedToMembershipID: assignee, DueAt: time.Now().Add(48 * time.Hour)})
		var c tasksports.CreateWorkItemResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create task: %d %s", r.status, r.body)
		}
		return c.WorkItemID
	}
	// a task can only be created for an active member, so buddy takes two and leaves afterwards
	taskA, taskB := newTask(buddy.membershipID), newTask(buddy.membershipID)
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+buddy.membershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left the company"}); r.status != http.StatusOK {
		t.Fatalf("deactivate buddy: %d %s", r.status, r.body)
	}
	mate, _ := mk("mate", role.SystemRoles.Tenant.SalesExecutive)
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+mate.membershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: lead.membershipID}); r.status != http.StatusOK {
		t.Fatalf("mate -> lead: %d %s", r.status, r.body)
	}

	sumPath := "/api/v1/tasks/work-items/handover-summary?assignee=" + buddy.membershipID
	sumResp := f.authedJSON(t, http.MethodGet, sumPath, leadTok, nil)
	var sum tasksports.HandoverSummaryResponse
	if sumResp.status != http.StatusOK || json.Unmarshal(sumResp.body, &sum) != nil || sum.Open != 2 || sum.OpenByState["pending"] != 2 {
		t.Errorf("tasks handover summary: %d %s, want the leaver's 2 pending tasks", sumResp.status, sumResp.body)
	}
	if r := f.authedJSON(t, http.MethodGet, sumPath, strangerTok, nil); r.status != http.StatusForbidden {
		t.Errorf("summary of a member outside the stranger's scope: %d, want 403", r.status)
	}

	bulk := func(tok string, req tasksports.BulkReassignWorkItemsRequest) httpResp {
		return f.authedJSON(t, http.MethodPost, "/api/v1/tasks/work-items/bulk-reassign", tok, req)
	}
	if r := bulk(leadTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: mate.membershipID, FromAssigneeMembershipID: buddy.membershipID}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("no reason: %d %s, want 422", r.status, r.body)
	}
	if r := bulk(leadTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: buddy.membershipID, Reason: "r", FromAssigneeMembershipID: buddy.membershipID}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("transfer to the leaver: %d %s, want 422", r.status, r.body)
	}
	if r := bulk(leadTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: mate.membershipID, Reason: "r"}); r.status != http.StatusBadRequest {
		t.Errorf("no selection: %d %s, want 400", r.status, r.body)
	}
	if r := bulk(strangerTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: mate.membershipID, Reason: "r", FromAssigneeMembershipID: buddy.membershipID}); r.status != http.StatusForbidden {
		t.Errorf("a caller without the reassign permission: %d %s, want 403", r.status, r.body)
	}
	r := bulk(leadTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: mate.membershipID, Reason: "left the company", FromAssigneeMembershipID: buddy.membershipID})
	var out tasksports.BulkReassignWorkItemsResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil || out.Assigned != 2 || out.Remaining != 0 || out.BatchID == "" {
		t.Fatalf("bulk reassign: %d %s, want 2 moved", r.status, r.body)
	}
	listed := f.authedJSON(t, http.MethodGet, "/api/v1/tasks/work-items?assignee="+mate.membershipID, owner.AccessToken, nil)
	var page tasksports.ListWorkItemsResponse
	if listed.status != http.StatusOK || json.Unmarshal(listed.body, &page) != nil {
		t.Fatalf("list: %d %s", listed.status, listed.body)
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
	r = bulk(leadTok, tasksports.BulkReassignWorkItemsRequest{ToAssigneeMembershipID: mate.membershipID, Reason: "again", FromAssigneeMembershipID: buddy.membershipID})
	if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil || out.Assigned != 0 {
		t.Errorf("repeat call: %d %s, want 0 moved", r.status, r.body)
	}
}
