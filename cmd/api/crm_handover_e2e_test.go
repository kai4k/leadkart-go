//go:build integration

// arch-test:no-timeout-needed — newE2EFixture* → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// ADR 0076 for CRM leads and Tasks, end to end on the wired stack: the unassigned pool
// (V5), the assignment target rule (W5), a leaver's handover (L1-L6: the handover queue, the
// summary, the reminders reaching the effective manager, the bulk transfer in every stage), and
// work items that follow the scope (W1).

package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmjobs "github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"
)

// seedCrmLead seeds a lead with an optional assignee ("" = the unassigned pool) in a stage.
// It goes through the shipped CRM queries rather than hand-written SQL: the create path
// for a live lead, and, for "converted", the row-locked read-modify-write the convert
// command itself performs — conversion is a state change, and the create path has no
// converted_at. Both are states the CRM routes refuse to write and the handover queue
// only ever reads.
func (f e2eFixture) seedCrmLead(t *testing.T, tenantID, assignee, stage string) string {
	t.Helper()
	id := ids.NewV7().String()
	converted := stage == crmlead.StageConverted.String()
	lead := crmtest.Lead{
		ID:       id,
		TenantID: tenantID,
		Name:     "Handover Lead",
		Phone:    uniquePhone(),
		Assignee: assignee,
		Stage:    stage,
	}
	if converted {
		lead.Stage = "" // the convert step below lands it in converted
	}
	crmtest.SeedLeads(t.Context(), t, f.Pool, lead)
	if converted {
		crmtest.MarkConverted(t.Context(), t, f.Pool, tenant.ID(tenantID), id, assignee)
	}
	return id
}

// phoneSeq makes every seeded lead's phone its own: a company's hand-entered leads may not share one.
var phoneSeq atomic.Int64

func uniquePhone() string {
	return fmt.Sprintf("+9198%08d", phoneSeq.Add(1))
}

func TestE2E_CrmHandover_PoolEligibilityLeaverAndBulkTransfer(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "handover")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }
	reportsTo := func(member, manager string) {
		t.Helper()
		if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+member+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: manager}); r.status != http.StatusOK {
			t.Fatalf("manager link: %d %s", r.status, r.body)
		}
	}
	mk := func(name, roleName string) (createdMember, string) {
		m := f.createMember(t, owner, name)
		f.assignRole(t, owner.AccessToken, m.membershipID, roleID(roleName))
		return m, f.loginToken(t, m.email, m.password)
	}
	manager, managerTok := mk("mgr", role.SystemRoles.Tenant.SalesManager)
	lead, leadTok := mk("lead", role.SystemRoles.Tenant.TeamLead)
	rep, repTok := mk("rep", role.SystemRoles.Tenant.SalesExecutive)
	buddy, _ := mk("buddy", role.SystemRoles.Tenant.SalesExecutive)
	stranger, _ := mk("stranger", role.SystemRoles.Tenant.SalesExecutive)
	reportsTo(lead.membershipID, manager.membershipID)
	reportsTo(rep.membershipID, lead.membershipID)
	reportsTo(buddy.membershipID, lead.membershipID)

	get := func(tok, path string) (int, []byte) {
		r := f.authedJSON(t, http.MethodGet, path, tok, nil)
		return r.status, r.body
	}
	listIDs := func(tok, query string) []string {
		t.Helper()
		st, body := get(tok, "/api/v1/crm/leads"+query)
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if st != http.StatusOK || json.Unmarshal(body, &page) != nil {
			t.Fatalf("list leads%s: %d %s", query, st, body)
		}
		out := make([]string, 0, len(page.Items))
		for _, it := range page.Items {
			out = append(out, it.ID)
		}
		slices.Sort(out)
		return out
	}
	assign := func(tok, leadID, to string) httpResp {
		return f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads/"+leadID+"/assign", tok, crmports.AssignLeadRequest{AssigneeMembershipID: to, Reason: "handover"})
	}

	// V5: the unassigned pool is visible to a Sales Manager (read_unassigned) and to nobody below
	pool := f.seedCrmLead(t, owner.TenantID, "", "new")
	if !slices.Contains(listIDs(managerTok, ""), pool) {
		t.Error("the sales manager does not see the unassigned pool")
	}
	if slices.Contains(listIDs(leadTok, ""), pool) {
		t.Error("a team lead sees the unassigned pool without crm.leads.read_unassigned")
	}
	if st, _ := get(repTok, "/api/v1/crm/leads/"+pool); st != http.StatusNotFound {
		t.Errorf("a sales executive reading a pool lead: %d, want 404", st)
	}
	if st, _ := get(managerTok, "/api/v1/crm/leads/"+pool); st != http.StatusOK {
		t.Errorf("the sales manager reading a pool lead: %d, want 200", st)
	}
	// W5: the manager hands the pool lead into their tree (200) but not to a stranger outside it (422)
	if r := assign(managerTok, pool, stranger.membershipID); r.status != http.StatusUnprocessableEntity {
		t.Errorf("pool lead to someone outside the manager's tree: %d %s, want 422", r.status, r.body)
	}
	if r := assign(managerTok, pool, rep.membershipID); r.status != http.StatusOK {
		t.Fatalf("pool lead into the tree: %d %s", r.status, r.body)
	}

	// the rep's book: an open lead, a customer (converted) and a lost one, plus a reminder on the open lead
	open := f.seedCrmLead(t, owner.TenantID, rep.membershipID, "new")
	customer := f.seedCrmLead(t, owner.TenantID, rep.membershipID, "converted")
	foreign := f.seedCrmLead(t, owner.TenantID, stranger.membershipID, "new")
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads/"+open+"/reminders", leadTok,
		crmports.CreateReminderRequest{AssignedToMembershipID: rep.membershipID, DueAt: time.Now().Add(time.Hour), Notes: "call back"}); r.status != http.StatusCreated {
		t.Fatalf("reminder: %d %s", r.status, r.body)
	}

	// W5: the team lead may hand the lead to a teammate, not to a stranger outside the team
	if r := assign(leadTok, open, stranger.membershipID); r.status != http.StatusUnprocessableEntity {
		t.Errorf("assign to a stranger: %d %s, want 422", r.status, r.body)
	}
	if r := assign(leadTok, customer, buddy.membershipID); r.status != http.StatusOK { // W6: a customer changes hands too
		t.Errorf("reassign a converted lead: %d %s, want 200", r.status, r.body)
	}
	if r := assign(leadTok, customer, rep.membershipID); r.status != http.StatusOK {
		t.Fatalf("hand it back: %d %s", r.status, r.body)
	}

	// L1, L2: the rep leaves; nothing is rewritten, the leads stay theirs and visible to the chain above
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/users/"+rep.membershipID+"/departures", owner.AccessToken, ports.MarkUserLeftRequest{Reason: "left the company"}); r.status != http.StatusOK {
		t.Fatalf("deactivate: %d %s", r.status, r.body)
	}
	// L4 (review G4 final I-4): the worker applies identity.membership_left.v1 right after the
	// deactivation and writes the leaver's stand-in (the API process does not consume events, so the
	// test runs the same refresher the worker's subscriber runs, on the real store and tree reader)
	custody := crmjobs.NewCustodyRefresher(crmadapters.NewReminderCustodyPG(f.Pool, pg.NewTransactor(f.Pool)),
		identityadapters.NewReportingTreePG(pg.NewTransactor(f.Pool), slog.New(slog.DiscardHandler), otel.Meter("test")))
	if n, err := custody.Refresh(t.Context(), tenant.ID(owner.TenantID), rep.membershipID); err != nil || n != 1 {
		t.Fatalf("refresh the leaver's custody = %d, %v; want the one pending reminder", n, err)
	}
	// W5: a target who has left is refused
	if r := assign(leadTok, f.seedCrmLead(t, owner.TenantID, buddy.membershipID, "new"), rep.membershipID); r.status != http.StatusUnprocessableEntity {
		t.Errorf("assign to a leaver: %d %s, want 422", r.status, r.body)
	}

	// the handover queue: the leavers' leads within the caller's scope
	queue := listIDs(leadTok, "?assignee_status=left")
	want := []string{open, customer, pool}
	slices.Sort(want)
	if !slices.Equal(queue, want) {
		t.Errorf("handover queue = %v, want %v", queue, want)
	}
	// the summary of what the leaver holds
	st, body := get(leadTok, "/api/v1/crm/leads/handover-summary?assignee="+rep.membershipID)
	var sum crmports.HandoverSummaryResponse
	if st != http.StatusOK || json.Unmarshal(body, &sum) != nil || sum.LeadsByStage["new"] != 2 || sum.LeadsByStage["converted"] != 1 || sum.PendingReminders != 1 {
		t.Errorf("handover summary: %d %s, want 2 new + 1 converted and 1 pending reminder", st, body)
	}
	if st, _ := get(leadTok, "/api/v1/crm/leads/handover-summary?assignee="+stranger.membershipID); st != http.StatusForbidden {
		t.Errorf("summary of a member outside the team: %d, want 403", st)
	}

	// L4: until the leads are reassigned, the leaver's reminders reach the effective manager
	remindersFor := func(tok, query string) int {
		t.Helper()
		st, body := get(tok, "/api/v1/crm/reminders"+query)
		var page struct {
			Items []struct{} `json:"items"`
		}
		if st != http.StatusOK || json.Unmarshal(body, &page) != nil {
			t.Fatalf("reminders%s: %d %s", query, st, body)
		}
		return len(page.Items)
	}
	if got := remindersFor(leadTok, "?responsible=me"); got != 1 {
		t.Errorf("the team lead's responsible reminders = %d, want the leaver's 1", got)
	}
	if got := remindersFor(managerTok, "?responsible=me"); got != 0 {
		t.Errorf("the manager above the stand-in has %d responsible reminders, want 0", got)
	}

	// L6: one call moves everything the leaver holds, converted lead and reminder included
	bulk := func(tok string, req crmports.BulkAssignLeadsRequest) httpResp {
		return f.authedJSON(t, http.MethodPost, "/api/v1/crm/leads/bulk-assign", tok, req)
	}
	if r := bulk(leadTok, crmports.BulkAssignLeadsRequest{ToAssigneeMembershipID: rep.membershipID, Reason: "r", FromAssigneeMembershipID: rep.membershipID}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("bulk to the leaver: %d %s, want 422", r.status, r.body)
	}
	if r := bulk(leadTok, crmports.BulkAssignLeadsRequest{ToAssigneeMembershipID: buddy.membershipID, Reason: "r", FromAssigneeMembershipID: stranger.membershipID}); r.status != http.StatusForbidden {
		t.Errorf("bulk from a member outside the scope: %d %s, want 403", r.status, r.body)
	}
	r := bulk(leadTok, crmports.BulkAssignLeadsRequest{ToAssigneeMembershipID: buddy.membershipID, Reason: "leaver", FromAssigneeMembershipID: rep.membershipID})
	var out crmports.BulkAssignLeadsResponse
	if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil || out.Assigned != 3 || out.Remaining != 0 || out.BatchID == "" {
		t.Fatalf("bulk transfer: %d %s, want 3 assigned", r.status, r.body)
	}
	if got := listIDs(leadTok, "?assignee_status=left"); len(got) != 0 {
		t.Errorf("the handover queue is %v after the transfer, want empty", got)
	}
	if got := listIDs(leadTok, "?owner="+buddy.membershipID); !slices.Contains(got, customer) {
		t.Errorf("the converted lead did not reach the new owner: %v", got)
	}
	if got := remindersFor(leadTok, "?owner="+buddy.membershipID); got != 1 {
		t.Errorf("the pending reminder moved with its lead: new owner has %d, want 1", got)
	}
	if got := remindersFor(leadTok, "?responsible=me"); got != 0 {
		t.Errorf("after the transfer the team lead stands in for %d reminders, want 0", got)
	}
	// a lead outside the scope in a list of ids is skipped, not moved
	r = bulk(leadTok, crmports.BulkAssignLeadsRequest{ToAssigneeMembershipID: buddy.membershipID, Reason: "r", LeadIDs: []string{foreign}})
	if r.status != http.StatusOK || json.Unmarshal(r.body, &out) != nil || out.Assigned != 0 || len(out.Skipped) != 1 || out.Skipped[0].Code != "lead_not_found" {
		t.Errorf("bulk of a foreign lead: %d %s, want it skipped as lead_not_found", r.status, r.body)
	}
}

// ADR 0076 W1, 2.3 for Tasks: the detail and every write on a work item follow the scope (404, the
// command does not run), the team lead sees the team's, and a reassignment target must be active and
// inside the actor's scope (422 assignee_not_eligible).
func TestE2E_Tasks_ScopeFollowsPermissions(t *testing.T) {
	t.Parallel()
	f := newE2EFixtureAt(t, time.Now)
	owner := f.registerAndLogin(t, "taskscope")
	roleID := func(name string) string { return f.roleIDByName(t, owner.AccessToken, name) }
	mk := func(name, roleName string) (createdMember, string) {
		m := f.createMember(t, owner, name)
		f.assignRole(t, owner.AccessToken, m.membershipID, roleID(roleName))
		return m, f.loginToken(t, m.email, m.password)
	}
	lead, leadTok := mk("lead", role.SystemRoles.Tenant.TeamLead)
	rep, repTok := mk("rep", role.SystemRoles.Tenant.SalesExecutive)
	stranger, strangerTok := mk("stranger", role.SystemRoles.Tenant.SalesExecutive)
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+rep.membershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: lead.membershipID}); r.status != http.StatusOK {
		t.Fatalf("rep -> lead: %d %s", r.status, r.body)
	}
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
	repTask, strangerTask := newTask(rep.membershipID), newTask(stranger.membershipID)
	path := func(id, action string) string { return "/api/v1/tasks/work-items/" + id + action }

	cases := []struct {
		name   string
		method string
		tok    string
		path   string
		body   any
		want   int
	}{
		{"the assignee reads their task", http.MethodGet, repTok, path(repTask, ""), nil, 200},
		{"a stranger cannot read it", http.MethodGet, strangerTok, path(repTask, ""), nil, 404},
		{"the team lead reads a report's task", http.MethodGet, leadTok, path(repTask, ""), nil, 200},
		{"the team lead cannot read a stranger's", http.MethodGet, leadTok, path(strangerTask, ""), nil, 404},
		{"a stranger cannot start it", http.MethodPost, strangerTok, path(repTask, "/start"), nil, 404},
		{"a stranger cannot cancel it", http.MethodPost, strangerTok, path(repTask, "/cancel"), tasksports.CancelWorkItemRequest{Reason: "x"}, 404},
		{"the team lead cannot start a stranger's", http.MethodPost, leadTok, path(strangerTask, "/start"), nil, 404},
		{"no reassign permission is 403 before the scope is judged", http.MethodPost, strangerTok, path(repTask, "/reassign"), tasksports.ReassignWorkItemRequest{NewAssigneeMembershipID: stranger.membershipID}, 403},
		{"reassign out of scope is 404 before the target is judged", http.MethodPost, leadTok, path(strangerTask, "/reassign"), tasksports.ReassignWorkItemRequest{NewAssigneeMembershipID: stranger.membershipID}, 404},
		{"the team lead reassigns to a stranger: not eligible", http.MethodPost, leadTok, path(repTask, "/reassign"), tasksports.ReassignWorkItemRequest{NewAssigneeMembershipID: stranger.membershipID}, 422},
		{"the team lead acts downward: start the report's task", http.MethodPost, leadTok, path(repTask, "/start"), nil, 200},
		{"the owner (all scope) reassigns to any active member", http.MethodPost, owner.AccessToken, path(repTask, "/reassign"), tasksports.ReassignWorkItemRequest{NewAssigneeMembershipID: stranger.membershipID}, 200},
	}
	for _, c := range cases {
		if r := f.authedJSON(t, c.method, c.path, c.tok, c.body); r.status != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, r.status, r.body, c.want)
		}
	}
	// the list follows the scope too
	listed := func(tok string) []string {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/tasks/work-items", tok, nil)
		var page tasksports.ListWorkItemsResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
			t.Fatalf("list tasks: %d %s", r.status, r.body)
		}
		out := make([]string, 0, len(page.Items))
		for _, it := range page.Items {
			out = append(out, it.ID)
		}
		slices.Sort(out)
		return out
	}
	// after the owner moved repTask to the stranger it is theirs; the team lead no longer sees it
	if got := listed(leadTok); slices.Contains(got, repTask) || slices.Contains(got, strangerTask) {
		t.Errorf("the team lead lists %v, want neither the reassigned task nor the stranger's", got)
	}
	if got := listed(strangerTok); !slices.Equal(got, func() []string { s := []string{repTask, strangerTask}; slices.Sort(s); return s }()) {
		t.Errorf("the stranger lists %v, want their two tasks", got)
	}
}
