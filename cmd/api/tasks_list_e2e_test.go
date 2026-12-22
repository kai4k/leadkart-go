//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"
)

// W3 lists plan 5, E4: the task list's filters and its three orders over HTTP, paged one row at a time.
func TestE2E_Tasks_FiltersAndSorts(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "tasksorts")
	mk := func(name, roleName string) createdMember {
		m := f.createMember(t, owner, name)
		f.assignRole(t, owner.AccessToken, m.membershipID, f.roleIDByName(t, owner.AccessToken, roleName))
		return m
	}
	head := mk("head", role.SystemRoles.Tenant.TeamLead)
	rep, other := mk("rep", role.SystemRoles.Tenant.SalesExecutive), mk("other", role.SystemRoles.Tenant.SalesExecutive)
	if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+rep.membershipID+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: head.membershipID}); r.status != http.StatusOK {
		t.Fatalf("rep -> head: %d %s", r.status, r.body)
	}

	// noon in India, so a task's business day is the date written
	at := func(day int) time.Time { return time.Date(2027, time.March, day, 6, 30, 0, 0, time.UTC) }
	create := func(assignee, kind, priority string, day int) string {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, "/api/v1/tasks/work-items", owner.AccessToken, tasksports.CreateWorkItemRequest{
			Type: kind, Priority: priority, Title: "Call the chemist", AssignedToMembershipID: assignee, DueAt: at(day)})
		var c tasksports.CreateWorkItemResponse
		if r.status != http.StatusCreated || json.Unmarshal(r.body, &c) != nil {
			t.Fatalf("create task: %d %s", r.status, r.body)
		}
		return c.WorkItemID
	}
	first := create(head.membershipID, "follow_up", "low", 20)
	second := create(rep.membershipID, "follow_up", "urgent", 10)
	third := create(other.membershipID, "follow_up", "high", 15)
	if r := f.authedJSON(t, http.MethodPost, "/api/v1/tasks/work-items/"+third+"/start", owner.AccessToken, nil); r.status >= http.StatusMultipleChoices {
		t.Fatalf("start: %d %s", r.status, r.body)
	}

	walk := func(query, sort string) []string {
		t.Helper()
		got, cursor := []string{}, ""
		for range 5 {
			r := f.authedJSON(t, http.MethodGet, "/api/v1/tasks/work-items?page_size=1"+query+cursor, owner.AccessToken, nil)
			var page tasksports.ListWorkItemsResponse
			if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil || page.Sort != sort {
				t.Fatalf("%q: %d %s, want sort %s", query, r.status, r.body, sort)
			}
			for _, it := range page.Items {
				got = append(got, it.ID)
			}
			if !page.HasMore {
				break
			}
			cursor = "&cursor=" + page.NextCursor
		}
		return got
	}
	for _, c := range []struct {
		query, sort string
		want        []string
	}{
		{"", "due:asc", []string{second, third, first}},
		{"&sort=due:asc", "due:asc", []string{second, third, first}},
		{"&sort=created:desc", "created:desc", []string{third, second, first}},
		{"&sort=priority:desc", "priority:desc", []string{second, third, first}},
		{"&state=in_progress", "due:asc", []string{third}},
		{"&state=pending&state=in_progress&priority=low&priority=high", "due:asc", []string{third, first}},
		{"&type=follow_up&sort=created:desc", "created:desc", []string{third, second, first}},
		{"&assignee=" + rep.membershipID + "&assignee=" + other.membershipID, "due:asc", []string{second, third}},
		{"&team=" + head.membershipID, "due:asc", []string{second, first}},
		{"&team=" + head.membershipID + "&assignee=" + other.membershipID, "due:asc", []string{second, third, first}},
		{"&due_from=2027-03-10&due_to=2027-03-15", "due:asc", []string{second, third}},
		{"&state=completed", "due:asc", []string{}},
	} {
		if got := walk(c.query, c.sort); !slices.Equal(got, c.want) {
			t.Errorf("%q: %v, want %v", c.query, got, c.want)
		}
	}

	refused := func(query, code string) {
		t.Helper()
		r := f.authedJSON(t, http.MethodGet, "/api/v1/tasks/work-items?"+query, owner.AccessToken, nil)
		if r.status != http.StatusBadRequest || !jsonHasError(r.body, code) {
			t.Errorf("?%s: %d %s, want 400 %s", query, r.status, r.body, code)
		}
	}
	refused("sort=due:desc", "invalid_sort")
	one := f.authedJSON(t, http.MethodGet, "/api/v1/tasks/work-items?page_size=1", owner.AccessToken, nil)
	var page tasksports.ListWorkItemsResponse
	if json.Unmarshal(one.body, &page) != nil || page.NextCursor == "" {
		t.Fatalf("first page: %d %s", one.status, one.body)
	}
	refused("sort=created:desc&cursor="+page.NextCursor, "invalid_cursor")

	// A filter outside the scope is not refused and widens nothing, over the real walks.
	repTok := f.loginToken(t, rep.email, rep.password)
	for query, want := range map[string][]string{
		"assignee=" + other.membershipID:                                    {},
		"assignee=" + head.membershipID + "&assignee=" + other.membershipID: {},
		"assignee=" + rep.membershipID + "&assignee=" + other.membershipID:  {second},
		"team=" + head.membershipID:                                         {second},
		"team=" + other.membershipID + "&sort=created:desc":                 {},
	} {
		r := f.authedJSON(t, http.MethodGet, "/api/v1/tasks/work-items?"+query, repTok, nil)
		var got tasksports.ListWorkItemsResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &got) != nil {
			t.Errorf("own scope ?%s: %d %s, want 200", query, r.status, r.body)
			continue
		}
		ids := []string{}
		for _, it := range got.Items {
			ids = append(ids, it.ID)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("own scope ?%s: %v, want %v", query, ids, want)
		}
	}
}

// W3 lists plan 5, E6: every view of the task list is a filter of one statement, so each answers
// every sort.
func TestE2E_Tasks_ViewSorts(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "taskviews")
	me := owner.MembershipID
	views := []string{
		"", "assignee=" + me, "team=" + me, "lead_id=" + me, "batch_id=" + me, "open=true", "state=completed",
	}
	for _, spec := range tasksports.ListSpecs() {
		for _, view := range views {
			for _, s := range spec.Sorts {
				path := "/api/v1/tasks/work-items?sort=" + s.Sort.String() + "&" + view
				if r := f.authedJSON(t, http.MethodGet, path, owner.AccessToken, nil); r.status != http.StatusOK {
					t.Errorf("%s: %d %s, want 200", path, r.status, r.body)
				}
			}
		}
	}
}
