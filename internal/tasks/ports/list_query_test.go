package ports

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// listAsCompanyReader drives the list handler for a caller who reads the whole company.
func listAsCompanyReader(t *testing.T, w *scopeWorld, rawQuery string) (*httptest.ResponseRecorder, workitem.ListFilter) {
	t.Helper()
	repo := &recordingWorkItems{}
	a := app.Application{Team: w.app.Team, Queries: app.Queries{ListWorkItems: query.NewListWorkItemsHandler(repo)}}
	r := canonicalTestCtx(t, w.claims(permission.IdentityPermissions.Tasks.WorkItems.ReadAll))
	r.URL.RawQuery = rawQuery
	rec := httptest.NewRecorder()
	handleListWorkItems(silent(), a).ServeHTTP(rec, r)
	return rec, repo.last
}

func TestListWorkItems_QueryReachesTheFilter(t *testing.T) {
	t.Parallel()
	w := newScopeWorld(t)

	_, f := listAsCompanyReader(t, w, "state=pending&state=in_progress&type=follow_up&priority=low&priority=high&due_from=2027-03-10&due_to=2027-03-15")
	if f.Order != "due:asc" || !slices.Equal(f.States, []workitem.State{workitem.StatePending, workitem.StateInProgress}) ||
		!slices.Equal(f.Types, []workitem.Type{workitem.TypeFollowUp}) || !slices.Equal(f.Priorities, []workitem.Priority{workitem.PriorityLow, workitem.PriorityHigh}) {
		t.Errorf("filter = %+v", f)
	}
	// business days in India; due_to includes its whole day
	from, to := time.Date(2027, 3, 9, 18, 30, 0, 0, time.UTC), time.Date(2027, 3, 15, 18, 30, 0, 0, time.UTC)
	if !f.DueFrom.Equal(from) || !f.DueTo.Equal(to) {
		t.Errorf("due range = %v..%v, want %v..%v", f.DueFrom, f.DueTo, from, to)
	}

	// team means the head and everyone below, added to the named assignees
	_, f = listAsCompanyReader(t, w, "team="+w.self+"&assignee="+w.outsider)
	got, want := slices.Sorted(slices.Values(f.Assignees)), slices.Sorted(slices.Values([]string{w.self, w.report, w.leaver, w.outsider}))
	if !slices.Equal(got, want) {
		t.Errorf("assignees = %v, want %v", got, want)
	}
}

func TestListWorkItems_EverySortServesEveryView(t *testing.T) {
	t.Parallel()
	w := newScopeWorld(t)
	id := uuid.NewString()
	views := []string{"", "assignee=" + id, "team=" + w.self, "lead_id=" + id, "batch_id=" + id, "open=true", "state=completed"}
	for _, spec := range []*listquery.ListSpec{workItemsSpec} {
		for _, s := range spec.Sorts {
			for _, view := range views {
				rec, f := listAsCompanyReader(t, w, "sort="+s.Sort.String()+"&"+view)
				if rec.Code != http.StatusOK || f.Order != s.Sort.String() {
					t.Errorf("sort=%s&%s: %d order %q", s.Sort, view, rec.Code, f.Order)
				}
			}
		}
	}
}

func TestListWorkItems_RefusesUnknownSortAndValues(t *testing.T) {
	t.Parallel()
	w := newScopeWorld(t)
	for raw, code := range map[string]string{
		"sort=due:desc": "invalid_sort", "state=nope": "", "due_before=today": "", "open=maybe": "",
	} {
		rec, _ := listAsCompanyReader(t, w, raw)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), code) {
			t.Errorf("?%s: %d %s, want 400 %s", raw, rec.Code, rec.Body, code)
		}
	}
}
