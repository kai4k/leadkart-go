package ports

import (
	"encoding/json"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// I-3 (ADR 0076 A1/A2): every reassignment of a task is a row anyone who may see the task can read:
// who moved it from whom to whom, why, and in which bulk batch; a leaver stays on the rows. The
// read follows the task's scope (404 outside it, like the detail).
func TestListWorkItemAssignments_ReadsTheTrailOfEveryReassignment(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	w := newScopeWorld(t)
	w.app.Queries.ListAssignments = query.NewListAssignmentsHandler(w.repo)

	// a bulk move of the leaver's tasks, then a single move of one of them
	rec := w.call(t, handleBulkReassignWorkItems(silent(), w.app), http.MethodPost, "/",
		`{"to_assignee_membership_id":"`+w.report+`","reason":"left the company","from_assignee_membership_id":"`+w.leaver+`"}`, p.ReadTeam)
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk: %d %s", rec.Code, rec.Body.String())
	}
	id := w.leavers[0]
	if rec := w.do(t, handleReassignWorkItem(silent(), w.app), w.claims(p.ReadTeam), id, `{"new_assignee_membership_id":"`+w.self+`","reason":"mine now"}`); rec.Code != http.StatusOK {
		t.Fatalf("single: %d %s", rec.Code, rec.Body.String())
	}

	rec = w.do(t, handleListWorkItemAssignments(silent(), w.app), w.claims(p.ReadTeam), id, "")
	var got ListWorkItemAssignmentsResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Items) != 2 {
		t.Fatalf("history: %d %s, want 2 rows", rec.Code, rec.Body.String())
	}
	single, bulk := got.Items[0], got.Items[1] // newest first
	if single.Assignee != w.self || single.PreviousAssignee != w.report || single.AssignedBy != w.self || single.Reason != "mine now" || single.BatchID != "" {
		t.Errorf("single move row %+v", single)
	}
	if bulk.PreviousAssignee != w.leaver || bulk.Assignee != w.report || bulk.Reason != "left the company" || bulk.BatchID == "" {
		t.Errorf("bulk move row %+v, want the leaver as previous assignee and a batch id", bulk)
	}

	// a task outside the caller's scope is 404, exactly like the detail
	rec = w.do(t, handleListWorkItemAssignments(silent(), w.app), w.claims(p.ReadTeam), w.outside, "")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"work_item_not_found"`) {
		t.Errorf("a task outside the scope: %d %s, want 404", rec.Code, rec.Body.String())
	}
}

// ADR 0076 L6 for Tasks, the twin of the CRM bulk transfer: the team lead moves a leaver's open
// tasks to one active member. Answer order: 400 malformed, 403 a source member outside the caller's
// scope, 422 reason and target, then the per-task result (404-equivalents are skips).

func (w *scopeWorld) call(t *testing.T, h http.Handler, method, target, body string, perms ...string) *httptest.ResponseRecorder {
	t.Helper()
	c := w.claims(perms...)
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body)))
	return rec
}

func (w *scopeWorld) repoAssignee(t *testing.T, id workitem.ID) string {
	t.Helper()
	wi, err := w.repo.GetByID(t.Context(), tenancy.ID(w.tid), id)
	if err != nil {
		t.Fatal(err)
	}
	return wi.AssignedToMembershipID()
}

func TestBulkReassign_Answers(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	tests := []struct {
		name  string
		body  func(w *scopeWorld) string
		perms []string
		want  int
		code  string
	}{
		{"not JSON", func(*scopeWorld) string { return `nope` }, []string{p.ReadTeam}, 400, "invalid_body"},
		{"target not a UUID", func(*scopeWorld) string {
			return `{"to_assignee_membership_id":"x","reason":"r","from_assignee_membership_id":"y"}`
		}, []string{p.ReadTeam}, 400, "invalid_membership_id"},
		{"a bad work item id", func(w *scopeWorld) string {
			return `{"to_assignee_membership_id":"` + w.report + `","reason":"r","work_item_ids":["x"]}`
		}, []string{p.ReadTeam}, 400, "invalid_work_item_id"},
		{"neither ids nor a source member", func(w *scopeWorld) string {
			return `{"to_assignee_membership_id":"` + w.report + `","reason":"r"}`
		}, []string{p.ReadTeam}, 400, "invalid_selection"},
		{"a source member outside the scope", func(w *scopeWorld) string {
			return `{"to_assignee_membership_id":"` + w.report + `","reason":"r","from_assignee_membership_id":"` + w.outsider + `"}`
		}, []string{p.ReadTeam}, 403, "forbidden"},
		{"no reason", func(w *scopeWorld) string {
			return `{"to_assignee_membership_id":"` + w.report + `","from_assignee_membership_id":"` + w.leaver + `"}`
		}, []string{p.ReadTeam}, 422, "reason_required"},
		{"a reason holding NUL", func(w *scopeWorld) string {
			return `{"to_assignee_membership_id":"` + w.report + `","reason":"a\u0000b","from_assignee_membership_id":"` + w.leaver + `"}`
		}, []string{p.ReadTeam}, 422, "reason_invalid_characters"},
		{"a reason over the limit", func(w *scopeWorld) string {
			return `{"to_assignee_membership_id":"` + w.report + `","reason":"` + strings.Repeat("a", 1001) + `","from_assignee_membership_id":"` + w.leaver + `"}`
		}, []string{p.ReadTeam}, 422, "reason_too_long"},
		{"source is the target", func(w *scopeWorld) string {
			return `{"to_assignee_membership_id":"` + w.leaver + `","reason":"r","from_assignee_membership_id":"` + w.leaver + `"}`
		}, []string{p.ReadTeam}, 422, "same_assignee"},
		{"a target outside the team", func(w *scopeWorld) string {
			return `{"to_assignee_membership_id":"` + w.outsider + `","reason":"r","from_assignee_membership_id":"` + w.leaver + `"}`
		}, []string{p.ReadTeam}, 422, "assignee_not_eligible"},
		{"an inactive target", func(w *scopeWorld) string {
			return `{"to_assignee_membership_id":"` + w.leaver + `","reason":"r","from_assignee_membership_id":"` + w.report + `"}`
		}, []string{p.ReadTeam}, 422, "assignee_not_eligible"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newScopeWorld(t)
			rec := w.call(t, handleBulkReassignWorkItems(silent(), w.app), http.MethodPost, "/", tc.body(w), tc.perms...)
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("%d %s, want %d %s", rec.Code, rec.Body.String(), tc.want, tc.code)
			}
			for _, id := range w.leavers {
				if got := w.repoAssignee(t, id); got != w.leaver {
					t.Errorf("a refused call moved a task to %s", got)
				}
			}
		})
	}
}

func TestBulkReassign_MovesALeaversOpenTasks(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	w := newScopeWorld(t)
	body := `{"to_assignee_membership_id":"` + w.report + `","reason":"left the company","from_assignee_membership_id":"` + w.leaver + `"}`
	rec := w.call(t, handleBulkReassignWorkItems(silent(), w.app), http.MethodPost, "/", body, p.ReadTeam)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var got BulkReassignWorkItemsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Assigned != 2 || got.BatchID == "" || got.Remaining != 0 || got.Skipped == nil || len(got.Skipped) != 0 {
		t.Fatalf("result %+v, want 2 moved, a batch id, none left, an empty skipped list", got)
	}
	for _, id := range w.leavers {
		if a := w.repoAssignee(t, id); a != w.report {
			t.Errorf("task still with %s", a)
		}
	}
}

func TestBulkReassign_NamedTasksOutsideTheScopeAreSkippedLikeMissingOnes(t *testing.T) {
	t.Parallel()
	w := newScopeWorld(t)
	body := `{"to_assignee_membership_id":"` + w.report + `","reason":"cover","work_item_ids":["` + w.leavers[0].String() + `","` + w.outside.String() + `"]}`
	rec := w.call(t, handleBulkReassignWorkItems(silent(), w.app), http.MethodPost, "/", body, permission.IdentityPermissions.Tasks.WorkItems.ReadTeam)
	var got BulkReassignWorkItemsResponse
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if got.Assigned != 1 || len(got.Skipped) != 1 || got.Skipped[0].WorkItemID != w.outside.String() || got.Skipped[0].Code != "work_item_not_found" {
		t.Fatalf("result %+v", got)
	}
}

func TestHandoverSummary_Answers(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	w := newScopeWorld(t)
	h := handleHandoverSummary(silent(), w.app)

	if rec := w.call(t, h, http.MethodGet, "/?assignee=nope", "", p.ReadTeam); rec.Code != 400 || !strings.Contains(rec.Body.String(), `"invalid_membership_id"`) {
		t.Errorf("bad id: %d %s", rec.Code, rec.Body.String())
	}
	if rec := w.call(t, h, http.MethodGet, "/?assignee="+w.outsider, "", p.ReadTeam); rec.Code != 403 {
		t.Errorf("outside the scope: %d, want 403", rec.Code)
	}
	rec := w.call(t, h, http.MethodGet, "/?assignee="+w.leaver, "", p.ReadTeam)
	var got HandoverSummaryResponse
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if got.AssigneeMembershipID != w.leaver || got.Open != 2 || got.OpenByState["pending"] != 2 {
		t.Fatalf("summary %+v, want the leaver's 2 pending tasks", got)
	}
}
