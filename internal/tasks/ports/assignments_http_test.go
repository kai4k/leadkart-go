package ports

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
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
