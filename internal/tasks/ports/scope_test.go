package ports

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
)

// ADR 0076 section 2.3, W1, W5 for Tasks: a work item is owned by the member it is assigned to,
// and the member who assigned it stays able to see it. own = those; team = the caller's reporting
// subtree; all = the company. A task outside the scope is a 404 on the detail and on every write
// (before the command runs); the target of a reassignment must be an active member inside the
// actor's scope, or any active member for an all-scope actor (422 assignee_not_eligible).

// team answers the TeamReader port: known members with their status, and who sits under whom.
type team struct {
	active map[string]bool
	under  map[string][]string
	failed bool
}

// Ancestors is the member and the chain above them, read back from under.
func (tm team) Ancestors(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	if tm.failed {
		return nil, errors.New("hierarchy down")
	}
	out := []hierarchy.Node{{ID: id, Left: !tm.active[id]}}
	for m, reports := range tm.under {
		if slices.Contains(reports, id) {
			out = append(out, hierarchy.Node{ID: m, Left: !tm.active[m], Depth: 1})
		}
	}
	return out, nil
}

func (tm team) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	if tm.failed {
		return nil, errors.New("hierarchy down")
	}
	act, known := tm.active[id]
	if !known {
		return nil, nil
	}
	out := []hierarchy.Node{{ID: id, Left: !act}}
	for _, r := range tm.under[id] {
		out = append(out, hierarchy.Node{ID: r, Left: !tm.active[r], Depth: 1})
	}
	return out, nil
}

type activeMembers struct{ team }

func (activeMembers) ManagerOf(context.Context, tenancy.ID, string) (string, error) {
	return "", nil
}

func (a activeMembers) ExistsCurrentInTenant(_ context.Context, _ tenancy.ID, id string) (bool, error) {
	return a.active[id], nil
}

type scopeWorld struct {
	tid                                string
	self, report, outsider, leaver     string
	boss, peer                         string // self's manager, and another member under that manager
	mine, teams, outside, assignedByMe workitem.ID
	leavers                            []workitem.ID
	repo                               *workitemtest.FakeRepository
	app                                app.Application
}

func newScopeWorld(t *testing.T) *scopeWorld {
	t.Helper()
	w := &scopeWorld{tid: uuid.NewString(), self: uuid.NewString(), report: uuid.NewString(), outsider: uuid.NewString(), leaver: uuid.NewString(), repo: workitemtest.NewFakeRepository(),
		boss: uuid.NewString(), peer: uuid.NewString()}
	tm := team{
		active: map[string]bool{w.self: true, w.report: true, w.outsider: true, w.leaver: false, w.boss: true, w.peer: true},
		under:  map[string][]string{w.self: {w.report, w.leaver}, w.boss: {w.self, w.peer}},
	}
	now := func() time.Time { return time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC) }
	add := func(to, by string) workitem.ID {
		id := workitem.ID(uuid.NewString())
		wi, err := workitem.NewManual(workitem.NewParams{
			ID: id, TenantID: tenancy.ID(w.tid), Type: workitem.TypeFollowUp, Priority: workitem.PriorityMedium, Title: "Call",
			AssignedToMembershipID: to, AssignedByMembershipID: by, CreatedByMembershipID: by,
			DueAt: now().Add(48 * time.Hour), Now: now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := w.repo.Add(t.Context(), wi); err != nil {
			t.Fatal(err)
		}
		return id
	}
	w.mine, w.teams, w.outside, w.assignedByMe = add(w.self, w.self), add(w.report, w.outsider), add(w.outsider, w.outsider), add(w.outsider, w.self)
	w.leavers = []workitem.ID{add(w.leaver, w.self), add(w.leaver, w.self)}
	reassign := command.NewReassignWorkItemHandler(w.repo, activeMembers{tm}, now)
	w.app = app.Application{
		Team: tm,
		Commands: app.Commands{
			BulkReassign:     command.NewBulkReassignWorkItemsHandler(reassign, w.repo, uuid.NewString),
			StartWorkItem:    command.NewStartWorkItemHandler(w.repo, now),
			CompleteWorkItem: command.NewCompleteWorkItemHandler(w.repo, now),
			CancelWorkItem:   command.NewCancelWorkItemHandler(w.repo, now),
			ReassignWorkItem: reassign,
			CreateWorkItem: command.NewCreateWorkItemHandler(w.repo, activeMembers{tm}, now,
				func() workitem.ID { return workitem.ID(uuid.NewString()) }),
		},
		Queries: app.Queries{GetWorkItem: query.NewGetWorkItemHandler(w.repo), ListWorkItems: query.NewListWorkItemsHandler(w.repo), HandoverSummary: query.NewHandoverSummaryHandler(w.repo),
			Dashboard: query.NewDashboardHandler(w.repo, now)},
	}
	return w
}

func (w *scopeWorld) claims(perms ...string) *jwt.Claims {
	p := permission.IdentityPermissions.Tasks.WorkItems
	return &jwt.Claims{MembershipID: w.self, TenantID: w.tid, TenantSlug: "acme", Permissions: append([]string{p.Read, p.Manage, p.Reassign}, perms...)}
}

func (w *scopeWorld) do(t *testing.T, h http.Handler, c *jwt.Claims, id workitem.ID, body string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body))
	r.SetPathValue("workItemId", id.String())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func (w *scopeWorld) state(t *testing.T, id workitem.ID) workitem.State {
	t.Helper()
	wi, err := w.repo.GetByID(t.Context(), tenancy.ID(w.tid), id)
	if err != nil {
		t.Fatal(err)
	}
	return wi.State()
}

func silent() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestWorkItemDetail_FollowsTheScope(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	w := newScopeWorld(t)
	tests := []struct {
		name  string
		perms []string
		id    func() workitem.ID
		want  int
	}{
		{"own: my task", nil, func() workitem.ID { return w.mine }, 200},
		{"own: a task I assigned to someone else", nil, func() workitem.ID { return w.assignedByMe }, 200},
		{"own: a report's task", nil, func() workitem.ID { return w.teams }, 404},
		{"own: a stranger's task", nil, func() workitem.ID { return w.outside }, 404},
		{"team: a report's task", []string{p.ReadTeam}, func() workitem.ID { return w.teams }, 200},
		{"team: a stranger's task", []string{p.ReadTeam}, func() workitem.ID { return w.outside }, 404},
		{"all: any task", []string{p.ReadAll}, func() workitem.ID { return w.outside }, 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := w.do(t, handleGetWorkItem(silent(), w.app), w.claims(tc.perms...), tc.id(), "")
			if rec.Code != tc.want {
				t.Fatalf("%d %s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
			if tc.want == 404 && !strings.Contains(rec.Body.String(), `"work_item_not_found"`) {
				t.Errorf("an out-of-scope task must look like a missing one: %s", rec.Body.String())
			}
		})
	}
}

func TestWorkItemWrites_OutOfScopeIs404AndTheCommandDoesNotRun(t *testing.T) {
	t.Parallel()
	log := silent()
	routes := map[string]struct {
		handler func(*scopeWorld) http.Handler
		body    string
	}{
		"start":    {func(w *scopeWorld) http.Handler { return handleStartWorkItem(log, w.app) }, ``},
		"complete": {func(w *scopeWorld) http.Handler { return handleCompleteWorkItem(log, w.app) }, ``},
		"cancel":   {func(w *scopeWorld) http.Handler { return handleCancelWorkItem(log, w.app) }, `{"reason":"no longer needed"}`},
		"reassign": {func(w *scopeWorld) http.Handler { return handleReassignWorkItem(log, w.app) }, `{"new_assignee_membership_id":"__SELF__","reason":"cover"}`},
	}
	for name, rt := range routes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newScopeWorld(t)
			body := strings.ReplaceAll(rt.body, "__SELF__", w.self)
			// a stranger's task: 404 with the missing-task code, nothing changed
			rec := w.do(t, rt.handler(w), w.claims(), w.outside, body)
			if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"work_item_not_found"`) {
				t.Fatalf("out of scope: %d %s, want 404 work_item_not_found", rec.Code, rec.Body.String())
			}
			if got := w.state(t, w.outside); got != workitem.StatePending {
				t.Errorf("the command ran: state %s", got)
			}
			// a manager acts downward: the same write on a report's task is allowed
			p := permission.IdentityPermissions.Tasks.WorkItems
			rec = w.do(t, rt.handler(w), w.claims(p.ReadTeam), w.teams, body)
			if rec.Code != http.StatusOK {
				t.Errorf("a team lead on a report's task: %d %s, want 200", rec.Code, rec.Body.String())
			}
			// the answer order: a malformed body is 400 whatever the task (before scope)
			if name == "cancel" {
				rec = w.do(t, rt.handler(w), w.claims(), w.outside, `nope`)
				if rec.Code != http.StatusBadRequest {
					t.Errorf("malformed body on an out-of-scope task: %d, want 400", rec.Code)
				}
			}
		})
	}
}

func TestReassign_TargetMustBeActiveAndInScope(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	tests := []struct {
		name   string
		perms  []string
		target func(w *scopeWorld) string
		want   int
	}{
		// the one task target rule: self, anyone under, colleagues with the same manager
		{"themselves", nil, func(w *scopeWorld) string { return w.self }, 200},
		{"an active report, without the team read tier", nil, func(w *scopeWorld) string { return w.report }, 200},
		{"a colleague with the same manager", nil, func(w *scopeWorld) string { return w.peer }, 200},
		{"their manager", []string{p.ReadTeam}, func(w *scopeWorld) string { return w.boss }, 422},
		{"an inactive report", []string{p.ReadTeam}, func(w *scopeWorld) string { return w.leaver }, 422},
		{"an active member of another team", []string{p.ReadTeam}, func(w *scopeWorld) string { return w.outsider }, 422},
		{"outside permission: their manager", []string{p.AssignOutsideTeam}, func(w *scopeWorld) string { return w.boss }, 200},
		{"outside permission: another team", []string{p.AssignOutsideTeam}, func(w *scopeWorld) string { return w.outsider }, 200},
		{"all: any active member", []string{p.ReadAll}, func(w *scopeWorld) string { return w.outsider }, 200},
		{"all: an inactive member", []string{p.ReadAll}, func(w *scopeWorld) string { return w.leaver }, 422},
		{"all: someone who is not a member", []string{p.ReadAll}, func(*scopeWorld) string { return uuid.NewString() }, 422},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newScopeWorld(t)
			body := `{"new_assignee_membership_id":"` + tc.target(w) + `","reason":"cover"}`
			rec := w.do(t, handleReassignWorkItem(silent(), w.app), w.claims(tc.perms...), w.mine, body)
			if rec.Code != tc.want || (tc.want == 422 && !strings.Contains(rec.Body.String(), `"assignee_not_eligible"`)) {
				t.Fatalf("%d %s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

// A new task follows the same target rule as reassignment.
func TestCreateWorkItem_AssigneeMustBeInReach(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	tests := []struct {
		name   string
		perms  []string
		target func(w *scopeWorld) string
		want   int
	}{
		{"themselves", nil, func(w *scopeWorld) string { return w.self }, 201},
		{"a report", nil, func(w *scopeWorld) string { return w.report }, 201},
		{"a colleague", nil, func(w *scopeWorld) string { return w.peer }, 201},
		{"their manager", nil, func(w *scopeWorld) string { return w.boss }, 422},
		{"another team, even with the team read tier", []string{p.ReadTeam}, func(w *scopeWorld) string { return w.outsider }, 422},
		{"outside permission: another team", []string{p.AssignOutsideTeam}, func(w *scopeWorld) string { return w.outsider }, 201},
		{"all: any active member", []string{p.ReadAll}, func(w *scopeWorld) string { return w.outsider }, 201},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newScopeWorld(t)
			body := `{"type":"follow_up","priority":"medium","title":"Call","due_at":"2026-11-22T09:00:00Z","assigned_to_membership_id":"` + tc.target(w) + `"}`
			rec := w.do(t, handleCreateWorkItem(silent(), w.app), w.claims(tc.perms...), w.mine, body)
			if rec.Code != tc.want || (tc.want == 422 && !strings.Contains(rec.Body.String(), `"assignee_not_eligible"`)) {
				t.Fatalf("%d %s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

// Without a manager there are no colleagues: the managerless are never one group.
func TestCreateWorkItem_NoManagerMeansNoColleagues(t *testing.T) {
	t.Parallel()
	w := newScopeWorld(t)
	c := w.claims()
	c.MembershipID = w.boss // boss and outsider both have no manager
	body := `{"type":"follow_up","priority":"medium","title":"Call","due_at":"2026-11-22T09:00:00Z","assigned_to_membership_id":"` + w.outsider + `"}`
	if rec := w.do(t, handleCreateWorkItem(silent(), w.app), c, w.mine, body); rec.Code != 422 {
		t.Fatalf("%d %s, want 422", rec.Code, rec.Body.String())
	}
}

// Review G4 M-2 and V-14: the dashboard counts follow the same scope as the list (the scope's members,
// leavers included, plus "assigned by me"); include_team without a team tier is 403.
func TestDashboard_CountsFollowTheScope(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	w := newScopeWorld(t)
	get := func(c *jwt.Claims, target string) (int, DashboardResponse) {
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
		rec := httptest.NewRecorder()
		handleDashboard(silent(), w.app).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody))
		var out DashboardResponse
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode: %v %s", err, rec.Body.String())
			}
		}
		return rec.Code, out
	}
	// own: mine, the one assigned to an outsider by me, and the two the leaver holds that I assigned
	if code, got := get(w.claims(), "/api/v1/tasks/work-items/dashboard"); code != 200 || got.TotalPending != 4 {
		t.Errorf("own: %d pending %d, want 200 and 4", code, got.TotalPending)
	}
	// mine: only what is assigned to me, not what I assigned to others
	if code, got := get(w.claims(p.ReadTeam), "/api/v1/tasks/work-items/dashboard?mine=true"); code != 200 || got.TotalPending != 1 || got.TotalInProgress != 0 {
		t.Errorf("mine: %d pending %d in progress %d, want 200, 1 and 0", code, got.TotalPending, got.TotalInProgress)
	}
	// team: me, my report and the leaver under me (inactive members stay counted, H4), plus assigned by me
	if code, got := get(w.claims(p.ReadTeam), "/api/v1/tasks/work-items/dashboard?include_team=true"); code != 200 || got.TotalPending != 5 {
		t.Errorf("team: %d pending %d, want 200 and 5", code, got.TotalPending)
	}
	if code, got := get(w.claims(p.ReadAll), "/api/v1/tasks/work-items/dashboard?include_team=true"); code != 200 || got.TotalPending != 6 {
		t.Errorf("all: %d pending %d, want 200 and 6", code, got.TotalPending)
	}
	if code, _ := get(w.claims(), "/api/v1/tasks/work-items/dashboard?include_team=true"); code != http.StatusForbidden {
		t.Errorf("include_team without a team tier: %d, want 403", code)
	}
}

// The list filter: the caller's assignee scope plus "assigned by me" (own), the subtree plus
// "assigned by me" (team), nothing (all); a scope that cannot be resolved is a 500 with an ERROR
// log, never an empty list.
func TestListWorkItems_ForwardsTheScope(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	w := newScopeWorld(t)
	list := func(c *jwt.Claims, a app.Application, target string) (*httptest.ResponseRecorder, *bytes.Buffer, workitem.ListFilter) {
		logs := &bytes.Buffer{}
		repo := &recordingWorkItems{}
		a.Queries.ListWorkItems = query.NewListWorkItemsHandler(repo)
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
		rec := httptest.NewRecorder()
		handleListWorkItems(slog.New(slog.NewTextHandler(logs, nil)), a).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody))
		return rec, logs, repo.last
	}
	for name, tc := range map[string]struct {
		perms []string
		want  []string
	}{
		"own":  {nil, []string{w.self}},
		"team": {[]string{p.ReadTeam}, []string{w.self, w.report, w.leaver}},
		"all":  {[]string{p.ReadAll}, nil},
	} {
		rec, _, f := list(w.claims(tc.perms...), w.app, "/api/v1/tasks/work-items")
		got, want := slices.Clone(f.SelfFilter), slices.Clone(tc.want)
		slices.Sort(got)
		slices.Sort(want)
		if rec.Code != 200 || !slices.Equal(got, want) || (tc.want != nil && f.AlsoAssignedBy != w.self) {
			t.Errorf("%s: %d, SelfFilter %v also-assigned-by %q, want %v and the caller", name, rec.Code, got, f.AlsoAssignedBy, want)
		}
	}
	broken := w.app
	broken.Team = team{failed: true}
	rec, logs, _ := list(w.claims(p.ReadTeam), broken, "/api/v1/tasks/work-items")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("an unresolved scope: %d (logs %q), want 500 and an ERROR log", rec.Code, logs.String())
	}
}

// N3 (M2): the dashboard counts are as of the injected clock, never the wall clock. The world's
// clock is 2026-11-20; every task falls due two days later, so they are upcoming (as of the wall clock they would be past).
func TestTasksHTTP_AsOfComesFromTheInjectedClock(t *testing.T) {
	t.Parallel()
	w := newScopeWorld(t)
	c := w.claims()
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
	rec := httptest.NewRecorder()
	handleDashboard(silent(), w.app).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/tasks/work-items/dashboard", http.NoBody))
	var out DashboardResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v %s", err, rec.Body.String())
	}
	if out.Upcoming == 0 {
		t.Errorf("upcoming %d of %d pending, want every due-in-two-days task upcoming as of the injected clock", out.Upcoming, out.TotalPending)
	}
}
