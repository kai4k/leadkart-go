package ports

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem/workitemtest"
	"github.com/stretchr/testify/require"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func canonicalTestCtx(t *testing.T, c *jwt.Claims) *http.Request {
	t.Helper()
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
	return httptest.NewRequestWithContext(ctx, http.MethodGet, "/", http.NoBody)
}

// ?assignee and ?batch_id reach the repository in canonical form, whatever the
// spelling; a padded, wrapped or nil id is a 400 and the repository is never called.
func TestListWorkItems_IDFiltersAreCanonical(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	canon := uuid.NewString()
	run := func(t *testing.T, target string) (*httptest.ResponseRecorder, *recordingWorkItems) {
		t.Helper()
		repo := &recordingWorkItems{}
		a := app.Application{Queries: app.Queries{ListWorkItems: query.NewListWorkItemsHandler(repo)}}
		rec := httptest.NewRecorder()
		r := canonicalTestCtx(t, operatorClaims(uuid.NewString(), true))
		r.URL.RawQuery = strings.SplitN(target, "?", 2)[1]
		handleListWorkItems(log, a).ServeHTTP(rec, r)
		return rec, repo
	}
	for name, spelled := range map[string]string{"uppercase": strings.ToUpper(canon), "urn": "urn:uuid:" + canon, "braces": "{" + canon + "}", "hyphenless": strings.ReplaceAll(canon, "-", "")} {
		rec, repo := run(t, "/x?assignee="+spelled+"&batch_id="+spelled)
		if rec.Code != http.StatusOK || repo.last.AssignedToMembershipID != canon || repo.last.BatchID != canon {
			t.Errorf("%s: %d assignee=%q batch=%q, want 200 and %q for both", name, rec.Code, repo.last.AssignedToMembershipID, repo.last.BatchID, canon)
		}
	}
	for name, bad := range map[string]string{"leading": "%20" + canon, "trailing": canon + "%20", "wrapped": "%20" + canon + "%20", "nil": "00000000-0000-0000-0000-000000000000"} {
		for _, q := range []string{"assignee", "batch_id"} {
			rec, repo := run(t, "/x?"+q+"="+bad)
			if rec.Code != http.StatusBadRequest || repo.calls != 0 {
				t.Errorf("?%s %s: %d (repo calls %d), want 400 and no repository call", q, name, rec.Code, repo.calls)
			}
		}
	}
}

// Body ids that are not exactly one non-nil UUID are refused before any command
// runs (the Application is empty: reaching a command would panic).
func TestTaskBodyIDs_PaddedWrappedAndNilAreRejected(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	id := uuid.NewString()
	for name, bad := range map[string]string{"leading": " " + id, "trailing": id + " ", "wrapped": " " + id + " ", "nil": "00000000-0000-0000-0000-000000000000"} {
		create := `{"type":"follow_up","assigned_to_membership_id":"` + bad + `","title":"t","due_at":"2030-01-01T00:00:00Z"}`
		createBatch := `{"type":"follow_up","assigned_to_membership_id":"` + id + `","batch_id":"` + bad + `","title":"t","due_at":"2030-01-01T00:00:00Z"}`
		reassign := `{"new_assignee_membership_id":"` + bad + `"}`
		for label, tc := range map[string]struct {
			h    http.Handler
			body string
		}{
			"create (assignee)": {handleCreateWorkItem(log, app.Application{}), create},
			"create (batch)":    {handleCreateWorkItem(log, app.Application{}), createBatch},
			"reassign":          {handleReassignWorkItem(log, app.Application{}), reassign},
		} {
			r := canonicalTestCtx(t, operatorClaims(uuid.NewString(), true))
			r.Body = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(tc.body)).Body
			r.SetPathValue("workItemId", id)
			rec := httptest.NewRecorder()
			tc.h.ServeHTTP(rec, r)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s with %s id: %d %s, want 400", label, name, rec.Code, rec.Body.String())
			}
		}
	}
}

// ----- canonical value reaches the command ----------------------------------

type recordingMemberships struct {
	mu   sync.Mutex
	seen []string
}

func (*recordingMemberships) ManagerOf(context.Context, tenancy.ID, string) (string, error) {
	return "", nil
}

func (m *recordingMemberships) ExistsCurrentInTenant(_ context.Context, _ tenancy.ID, membershipID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seen = append(m.seen, membershipID)
	return true, nil
}

func TestTaskBodyIDs_CanonicalValueReachesTheCommand(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	assignee, batch, newAssignee := uuid.NewString(), uuid.NewString(), uuid.NewString()
	claims := operatorClaims(uuid.NewString(), true)
	repo := workitemtest.NewFakeRepository()
	members := &recordingMemberships{}
	now := func() time.Time { return time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC) }
	a := app.Application{Commands: app.Commands{
		CreateWorkItem:   command.NewCreateWorkItemHandler(repo, members, now, func() workitem.ID { return workitem.ID(uuid.NewString()) }),
		ReassignWorkItem: command.NewReassignWorkItemHandler(repo, members, now),
	}, Queries: app.Queries{GetWorkItem: query.NewGetWorkItemHandler(repo)}}
	post := func(h http.Handler, body, pathID string) *httptest.ResponseRecorder {
		r := canonicalTestCtx(t, claims)
		r.Method = http.MethodPost
		r.Body = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body)).Body
		if pathID != "" {
			r.SetPathValue("workItemId", pathID)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	create := `{"type":"follow_up","assigned_to_membership_id":"` + strings.ToUpper(assignee) + `","batch_id":"` + strings.ToUpper(batch) + `","title":"t","due_at":"2030-01-01T00:00:00Z"}`
	rec := post(handleCreateWorkItem(log, a), create, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created *workitem.WorkItem
	for _, w := range repo.ByID {
		created = w
	}
	if created.AssignedToMembershipID() != assignee || created.BatchID() != batch {
		t.Fatalf("create stored assignee=%q batch=%q, want canonical %q / %q", created.AssignedToMembershipID(), created.BatchID(), assignee, batch)
	}
	if len(members.seen) != 1 || members.seen[0] != assignee {
		t.Fatalf("membership probe saw %v, want [%s]", members.seen, assignee)
	}

	rec = post(handleReassignWorkItem(log, a), `{"new_assignee_membership_id":"`+strings.ToUpper(newAssignee)+`","reason":"cover"}`, created.ID().String())
	if rec.Code != http.StatusOK {
		t.Fatalf("reassign: %d %s", rec.Code, rec.Body.String())
	}
	if got := repo.ByID[created.ID()].AssignedToMembershipID(); got != newAssignee {
		t.Fatalf("reassign stored assignee %q, want canonical %q", got, newAssignee)
	}
}

// recordingWorkItems implements only ListPage; the embedded nil Repository
// panics on any other call, so the test also proves nothing else is reached.
type recordingWorkItems struct {
	workitem.Repository
	mu    sync.Mutex
	calls int
	last  workitem.ListFilter
}

func (r *recordingWorkItems) ListPage(_ context.Context, _ tenancy.ID, f workitem.ListFilter, _ pagination.Cursor, _ int) (pagination.Page[*workitem.WorkItem], error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.last = f
	return pagination.Page[*workitem.WorkItem]{}, nil
}

func operatorClaims(membershipID string, super bool, perms ...string) *jwt.Claims {
	return &jwt.Claims{
		MembershipID: membershipID,
		TenantID:     uuid.NewString(),
		TenantSlug:   authn.PlatformTenantSlug,
		IsPlatform:   true,
		IsSuperUser:  super,
		Permissions:  perms,
	}
}

// The web's handover pages read the tasks of one lead (lead_id) and only the open ones (open=true),
// and neither may widen what the caller's scope shows: the scope filter is still forwarded.
func TestHandleListWorkItems_LeadAndOpenFilters(t *testing.T) {
	t.Parallel()
	self, lead := uuid.NewString(), uuid.NewString()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	run := func(target string) (*httptest.ResponseRecorder, *recordingWorkItems) {
		repo := &recordingWorkItems{}
		a := app.Application{Queries: app.Queries{ListWorkItems: query.NewListWorkItemsHandler(repo)}}
		c := operatorClaims(self, false)
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
		rec := httptest.NewRecorder()
		handleListWorkItems(log, a).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody))
		return rec, repo
	}
	rec, repo := run("/api/v1/tasks/work-items?lead_id=" + lead + "&open=true")
	if rec.Code != http.StatusOK || repo.last.LeadID != lead || !repo.last.OpenOnly {
		t.Fatalf("lead_id+open: %d %s, forwarded lead %q open %v; want lead %s and open", rec.Code, rec.Body.String(), repo.last.LeadID, repo.last.OpenOnly, lead)
	}
	if !slices.Equal(repo.last.SelfFilter, []string{self}) {
		t.Fatalf("the scope filter must still narrow a lead read: SelfFilter = %q, want [%s]", repo.last.SelfFilter, self)
	}
	if rec, repo = run("/api/v1/tasks/work-items"); rec.Code != http.StatusOK || repo.last.LeadID != "" || repo.last.OpenOnly {
		t.Fatalf("no filters: lead %q open %v", repo.last.LeadID, repo.last.OpenOnly)
	}
	for _, bad := range []string{"lead_id=nope", "open=maybe"} {
		if rec, _ = run("/api/v1/tasks/work-items?" + bad); rec.Code != http.StatusBadRequest {
			t.Errorf("?%s = %d, want 400", bad, rec.Code)
		}
	}
}

// Platform-tenant membership is not scope authority: a zero-permission platform
// member is narrowed to their own work items (another assignee only narrows that),
// a super user and an operator holding platform.tenants.view are not.
func TestHandleListWorkItems_PlatformMemberNarrowing(t *testing.T) {
	t.Parallel()
	view := permission.IdentityPermissions.Platform.TenantsView
	other := uuid.NewString()
	tests := []struct {
		name     string
		claims   func(self string) *jwt.Claims
		wantSelf bool
	}{
		{"zero-permission platform member is narrowed", func(m string) *jwt.Claims { return operatorClaims(m, false) }, true},
		{"super user is not narrowed", func(m string) *jwt.Claims { return operatorClaims(m, true) }, false},
		{"operator with platform.tenants.view is not narrowed", func(m string) *jwt.Claims { return operatorClaims(m, false, view) }, false},
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	run := func(t *testing.T, c *jwt.Claims, target string) (*httptest.ResponseRecorder, *recordingWorkItems) {
		t.Helper()
		repo := &recordingWorkItems{}
		a := app.Application{Queries: app.Queries{ListWorkItems: query.NewListWorkItemsHandler(repo)}}
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
		rec := httptest.NewRecorder()
		handleListWorkItems(log, a).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody))
		return rec, repo
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			self := uuid.NewString()
			rec, repo := run(t, tc.claims(self), "/api/v1/tasks/work-items")
			if rec.Code != http.StatusOK || repo.calls != 1 {
				t.Fatalf("plain list: %d %s (repo calls %d)", rec.Code, rec.Body.String(), repo.calls)
			}
			if gotSelf := slices.Equal(repo.last.SelfFilter, []string{self}); gotSelf != tc.wantSelf {
				t.Fatalf("SelfFilter forwarded = %q, narrowed=%v, want narrowed=%v", repo.last.SelfFilter, gotSelf, tc.wantSelf)
			}
			rec, repo = run(t, tc.claims(self), "/api/v1/tasks/work-items?assignee="+other)
			if rec.Code != http.StatusOK || repo.last.AssignedToMembershipID != other || slices.Equal(repo.last.SelfFilter, []string{self}) != tc.wantSelf {
				t.Fatalf("?assignee=other: %d %s, assignee %q scope %q: the filter must reach the store beside the scope", rec.Code, rec.Body.String(), repo.last.AssignedToMembershipID, repo.last.SelfFilter)
			}
		})
	}
}

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestHandleListWorkItems_RefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := app.Application{Queries: app.Queries{ListWorkItems: query.NewListWorkItemsHandler(&recordingWorkItems{})}}
	c := operatorClaims(uuid.NewString(), true)
	bindtest.ForTenant(t, pagination.ListTasksWorkItems, c.TenantID,
		nil, // the cursor is minted by the Postgres reader: see bindtest.Page1
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{Key: "due:asc", SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		func(cursor string) *httptest.ResponseRecorder {
			ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
			rec := httptest.NewRecorder()
			handleListWorkItems(log, a).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/?cursor="+url.QueryEscape(cursor), http.NoBody))
			return rec
		})
}

// An `assignee` or `team` outside the caller's scope is never refused: the filter is cut with what the caller already
// sees (ADR 0076 section 2.3, tasks they assigned included), so it may return rows or an empty page, never more.
func TestListWorkItems_FiltersOutsideTheScopeOnlyNarrow(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Tasks.WorkItems
	w := newScopeWorld(t)
	h := handleListWorkItems(silent(), w.app)

	for name, tc := range map[string]struct {
		query string
		perms []string
		want  []string
	}{
		"own: an outsider shows only what I assigned them": {"assignee=" + w.outsider, nil, []string{w.assignedByMe.String()}},
		"team: the same":                        {"assignee=" + w.outsider, []string{p.ReadTeam}, []string{w.assignedByMe.String()}},
		"own: an outsider's team is the same":   {"team=" + w.outsider, nil, []string{w.assignedByMe.String()}},
		"own: a report's tasks are not mine":    {"assignee=" + w.report, nil, []string{}},
		"own: my team is not my scope":          {"team=" + w.self + "&assignee=" + w.report, nil, []string{w.mine.String(), w.leavers[0].String(), w.leavers[1].String()}},
		"all: an outsider shows all their work": {"assignee=" + w.outsider, []string{p.ReadAll}, []string{w.outside.String(), w.assignedByMe.String()}},
	} {
		rec := w.call(t, h, http.MethodGet, "/?"+tc.query, "", tc.perms...)
		var got ListWorkItemsResponse
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Errorf("%s: %d %s, want 200", name, rec.Code, rec.Body.String())
			continue
		}
		ids := []string{}
		for _, it := range got.Items {
			ids = append(ids, it.ID)
		}
		slices.Sort(ids)
		slices.Sort(tc.want)
		if !slices.Equal(ids, tc.want) {
			t.Errorf("%s: %v, want %v", name, ids, tc.want)
		}
	}
}

// Path ids are canonicalised before they reach a command: any spelling
// uuid.Parse accepts comes out lowercase-hyphenated.
func TestPathIDParsers_Canonical(t *testing.T) {
	t.Parallel()
	const canon = "0190a000-0000-7000-8000-0000000000ab"
	tests := []struct {
		name  string
		parse func(w http.ResponseWriter, r *http.Request) (string, bool)
		param string
	}{
		{"workItemId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parseWorkItemID(w, r)
			return string(id), ok
		}, "workItemId"},
	}
	for _, tc := range tests {
		for _, in := range []string{canon, strings.ToUpper(canon), "urn:uuid:" + canon, "{" + canon + "}", strings.ReplaceAll(canon, "-", "")} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			r.SetPathValue(tc.param, in)
			got, ok := tc.parse(httptest.NewRecorder(), r)
			if !ok || got != canon {
				t.Errorf("%s(%q) = %q, %v; want %q, true", tc.name, in, got, ok, canon)
			}
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue(tc.param, "nope")
		rec := httptest.NewRecorder()
		if _, ok := tc.parse(rec, r); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("%s(nope): ok=%v status=%d, want false 400", tc.name, ok, rec.Code)
		}
	}
}

// ADR 0074 for Tasks: a work-item write answers the body GET returns to a caller who
// may read it; 204 to one who may not; 204 (never an error) when the follow-up read
// fails after the write committed.

type failingItems struct{ workitem.Repository }

func (failingItems) GetByID(context.Context, tenancy.ID, workitem.ID) (*workitem.WorkItem, error) {
	return nil, errors.New("read side down")
}

func writeAnswerRequest(t *testing.T, tid, member string, perms ...string) *http.Request {
	t.Helper()
	c := &jwt.Claims{MembershipID: member, TenantID: tid, TenantSlug: "acme", Permissions: perms}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
	return httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody)
}

func TestWriteWorkItemResult_TheGETBodyThe204AndTheReadFailure(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	read := permission.IdentityPermissions.Tasks.WorkItems.Read
	manage := permission.IdentityPermissions.Tasks.WorkItems.Manage
	tid, id := uuid.NewString(), uuid.NewString()
	member := uuid.NewString()
	repo := workitemtest.NewFakeRepository()
	w, err := workitem.NewManual(workitem.NewParams{
		ID: workitem.ID(id), TenantID: tenancy.ID(tid), Type: workitem.TypeFollowUp, Priority: workitem.PriorityMedium,
		Title: "Call the chemist", AssignedToMembershipID: member, AssignedByMembershipID: member, CreatedByMembershipID: member,
		DueAt: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC), Now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("workitem.NewManual: %v", err)
	}
	if err := repo.Add(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	working := app.Application{Queries: app.Queries{GetWorkItem: query.NewGetWorkItemHandler(repo)}}
	broken := app.Application{Queries: app.Queries{GetWorkItem: query.NewGetWorkItemHandler(failingItems{repo})}}

	get := httptest.NewRecorder()
	gr := writeAnswerRequest(t, tid, member, read)
	gr.SetPathValue("workItemId", id)
	handleGetWorkItem(log, working).ServeHTTP(get, gr)
	if get.Code != http.StatusOK {
		t.Fatalf("GET: %d %s", get.Code, get.Body.String())
	}

	tests := []struct {
		name       string
		app        app.Application
		perms      []string
		wantStatus int
		wantBody   string
	}{
		{"a reader gets the GET's body", working, []string{read, manage}, http.StatusOK, get.Body.String()},
		{"a writer without read gets 204", working, []string{manage}, http.StatusNoContent, ""},
		{"a read failing after the commit is 204", broken, []string{read, manage}, http.StatusNoContent, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			writeWorkItemResult(rec, log, writeAnswerRequest(t, tid, member, tt.perms...), tt.app, tenancy.ID(tid), workitem.ID(id), "start work item", nil)
			if rec.Code != tt.wantStatus || rec.Body.String() != tt.wantBody {
				t.Fatalf("%d %q, want %d %q", rec.Code, rec.Body.String(), tt.wantStatus, tt.wantBody)
			}
		})
	}
}
