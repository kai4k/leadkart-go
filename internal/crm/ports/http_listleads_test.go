package ports

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	cmdquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/app/query/querytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/stretchr/testify/require"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Ids in a request body or query reach the repository/command in canonical
// form, or the request is refused: a padded id, a wrapped id and the nil UUID
// are 400, never trimmed and never forwarded raw.
func TestListLeads_OwnerFilterIsCanonical(t *testing.T) {
	t.Parallel()
	canon := uuid.NewString()
	for name, c := range map[string]struct {
		spelled  string
		accepted bool
	}{
		"canonical": {canon, true}, "uppercase": {strings.ToUpper(canon), true}, "urn": {"urn:uuid:" + canon, false},
		"braces": {"{" + canon + "}", false}, "hyphenless": {strings.ReplaceAll(canon, "-", ""), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := &recordingLeadsRepo{}
			h := handleListLeads(silentLog(), newH8App(repo))
			req := httptest.NewRequestWithContext(h8Ctx(t.Context(), h8Claims(uuid.NewString(), true)),
				http.MethodGet, "/api/v1/crm/leads?owner="+c.spelled, http.NoBody)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if !c.accepted {
				if rec.Code != http.StatusBadRequest || repo.calls != 0 {
					t.Fatalf("status %d (repo calls %d), want 400 and no read", rec.Code, repo.calls)
				}
				return
			}
			if rec.Code != http.StatusOK || !slices.Equal(ownerSet(repo.last.Owner), []string{canon}) {
				t.Fatalf("status %d, owner reaching the repository = %q, want 200 and [%q]", rec.Code, ownerSet(repo.last.Owner), canon)
			}
		})
	}
}

func TestCrmIDs_PaddedWrappedAndNilAreRejected(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	ctx := func(t *testing.T) *http.Request {
		t.Helper()
		return httptest.NewRequestWithContext(h8Ctx(t.Context(), h8Claims(uuid.NewString(), true)), http.MethodGet, "/", http.NoBody)
	}
	for name, bad := range map[string]string{
		"leading space": "%20" + id, "trailing space": id + "%20", "wrapped": "%20" + id + "%20",
		"nil uuid": "00000000-0000-0000-0000-000000000000",
	} {
		repo := &recordingLeadsRepo{}
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(h8Ctx(t.Context(), h8Claims(uuid.NewString(), true)), http.MethodGet, "/api/v1/crm/leads?assignee="+bad, http.NoBody)
		handleListLeads(silentLog(), newH8App(repo)).ServeHTTP(rec, r)
		if rec.Code != http.StatusBadRequest || repo.calls != 0 {
			t.Errorf("leads ?assignee %s: %d (repo calls %d), want 400 and no repository call", name, rec.Code, repo.calls)
		}
		for _, q := range []string{"assignee", "lead_id"} {
			rec = httptest.NewRecorder()
			r = httptest.NewRequestWithContext(h8Ctx(t.Context(), h8Claims(uuid.NewString(), true)), http.MethodGet, "/api/v1/crm/reminders?"+q+"="+bad, http.NoBody)
			handleListReminders(silentLog(), newH8App(repo)).ServeHTTP(rec, r)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("reminders ?%s %s: %d %s, want 400", q, name, rec.Code, rec.Body.String())
			}
		}
		// Bodies: an empty Application proves the request is refused before any command runs.
		decoded := strings.NewReplacer("%20", " ").Replace(bad)
		for label, h := range map[string]struct {
			handler http.Handler
			body    string
			param   string
		}{
			"assign lead":     {handleAssignLead(silentLog(), newH8App(repo)), `{"assignee_membership_id":"` + decoded + `"}`, "leadId"},
			"create reminder": {handleCreateReminder(silentLog(), newH8App(repo)), `{"assigned_to_membership_id":"` + decoded + `","due_at":"2030-01-01T00:00:00Z"}`, "leadId"},
		} {
			r = ctx(t)
			r.Body = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(h.body)).Body
			r.SetPathValue(h.param, id)
			rec = httptest.NewRecorder()
			h.handler.ServeHTTP(rec, r)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s body %s: %d %s, want 400", label, name, rec.Code, rec.Body.String())
			}
		}
	}
}

func bulkCall(t *testing.T, w *accessWorld, perms []string, body string) *httptest.ResponseRecorder {
	t.Helper()
	body = strings.ReplaceAll(strings.ReplaceAll(body, "__OWNER__", w.owner), "__OTHER__", w.other)
	body = strings.ReplaceAll(body, "__LEAD__", w.leadID)
	req := httptest.NewRequestWithContext(h8Ctx(t.Context(), w.claims(w.other, perms...)), http.MethodPost, "/api/v1/crm/leads/bulk-assign", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handleBulkAssignLeads(silentLog(), w.app).ServeHTTP(rec, req)
	return rec
}

// ADR 0076 L6, W2, W5: the answer order is 400 (malformed), 403 (a source member outside the
// caller's scope), 422 (reason, target), then the per-lead result; a lead the caller cannot see is
// skipped as lead_not_found, never moved.
func TestHandleBulkAssignLeads_AnswersInOrder(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	tests := []struct {
		name     string
		perms    []string
		body     string
		want     int
		wantCode string
	}{
		{"not JSON", nil, `nope`, 400, "invalid_body"},
		{"target is not a uuid", nil, `{"to_assignee_membership_id":"x","reason":"r","lead_ids":["__LEAD__"]}`, 400, "invalid_membership_id"},
		{"a lead id is not a uuid", nil, `{"to_assignee_membership_id":"__OTHER__","reason":"r","lead_ids":["x"]}`, 400, "invalid_lead_id"},
		{"neither lead ids nor a source", nil, `{"to_assignee_membership_id":"__OTHER__","reason":"r"}`, 400, "invalid_selection"},
		{"both lead ids and a source", nil, `{"to_assignee_membership_id":"__OTHER__","reason":"r","lead_ids":["__LEAD__"],"from_assignee_membership_id":"__OWNER__"}`, 400, "invalid_selection"},
		{"a stage that does not exist", []string{p.ReadAll}, `{"to_assignee_membership_id":"__OTHER__","reason":"r","from_assignee_membership_id":"__OWNER__","stages":["won"]}`, 400, "invalid_stage"},
		{"a source member outside the scope", nil, `{"to_assignee_membership_id":"__OTHER__","reason":"r","from_assignee_membership_id":"__OWNER__"}`, 403, "forbidden"},
		{"no reason", []string{p.ReadAll}, `{"to_assignee_membership_id":"__OTHER__","reason":" ","lead_ids":["__LEAD__"]}`, 422, "reason_required"},
		{"a target outside the scope", nil, `{"to_assignee_membership_id":"__OWNER__","reason":"r","lead_ids":["__LEAD__"]}`, 422, "assignee_not_eligible"},
		// I-6: a reason the history cannot hold is a 422 with the single assignment's codes, not a 500
		{"a reason holding NUL", []string{p.ReadAll}, `{"to_assignee_membership_id":"__OTHER__","reason":"a\u0000b","lead_ids":["__LEAD__"]}`, 422, "reason_invalid_characters"},
		{"a reason over the limit", []string{p.ReadAll}, `{"to_assignee_membership_id":"__OTHER__","reason":"` + strings.Repeat("a", 1001) + `","lead_ids":["__LEAD__"]}`, 422, "reason_too_long"},
		// M-4: moving a member's leads to the same member
		{"source is the target", []string{p.ReadAll}, `{"to_assignee_membership_id":"__OWNER__","reason":"r","from_assignee_membership_id":"__OWNER__"}`, 422, "same_assignee"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newAccessWorld(t)
			rec := bulkCall(t, w, tc.perms, tc.body)
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), `"`+tc.wantCode+`"`) {
				t.Fatalf("%d %s, want %d %s", rec.Code, rec.Body.String(), tc.want, tc.wantCode)
			}
			if w.lead(t).AssigneeMembershipID() != w.owner {
				t.Error("a refused call moved the lead")
			}
		})
	}
}

func TestHandleBulkAssignLeads_MovesWhatTheCallerMayAndSkipsTheRest(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	w := newAccessWorld(t)
	missing := uuid.NewString()
	body := `{"to_assignee_membership_id":"__OTHER__","reason":"leaver","lead_ids":["__LEAD__","` + missing + `"]}`

	// the caller (w.other, own scope) cannot see the lead: it is skipped, with the unknown id, as lead_not_found
	rec := bulkCall(t, w, []string{p.ReadTeam}, body)
	var out BulkAssignLeadsResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if out.Assigned != 0 || len(out.Skipped) != 2 || out.Skipped[0].Code != "lead_not_found" || out.BatchID == "" {
		t.Fatalf("result %+v, want both skipped as lead_not_found", out)
	}
	if w.lead(t).AssigneeMembershipID() != w.owner {
		t.Fatal("a lead outside the scope moved")
	}

	// an all-scope caller moves it
	rec = bulkCall(t, w, []string{p.ReadAll}, body)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Assigned != 1 || len(out.Skipped) != 1 {
		t.Fatalf("all scope: %d %s", rec.Code, rec.Body.String())
	}
	if w.lead(t).AssigneeMembershipID() != w.other {
		t.Fatalf("lead held by %s, want the target", w.lead(t).AssigneeMembershipID())
	}
}

// fakeDirectory answers the company's members who have left and each member's effective manager.
type fakeDirectory struct {
	left    []string
	manager map[string]string
	members []string // when non-nil, the only members of the company
}

func (d fakeDirectory) LeftMemberIDs(context.Context, tenancy.ID) ([]string, error) {
	return slices.Clone(d.left), nil
}

func (d fakeDirectory) EffectiveManager(_ context.Context, _ tenancy.ID, member string) (string, error) {
	return d.manager[member], nil
}

// IsCurrentMember: current unless listed as left; with members set, only those are members.
func (d fakeDirectory) IsCurrentMember(_ context.Context, _ tenancy.ID, member string) (bool, error) {
	if d.members != nil && !slices.Contains(d.members, member) {
		return false, nil
	}
	return !slices.Contains(d.left, member), nil
}

type fakeHoldings struct{ got string }

func (f *fakeHoldings) HoldingsOf(_ context.Context, _ tenancy.ID, member string) (crmlead.Holdings, error) {
	f.got = member
	return crmlead.Holdings{LeadsByStage: map[string]int{"new": 2, "converted": 1}, PendingReminders: 3}, nil
}

// ADR 0076 section 5.1: GET /crm/leads?assignee_status=left is the handover queue, the leads
// held by members who have left, within the caller's scope: the company's left members for an
// all-scope caller, the left members of the team for a team lead, none for anyone else.
func TestListLeads_AssigneeStatusLeft(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	self, report, leaverInTeam, leaverElsewhere := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	tests := []struct {
		name  string
		perms []string
		query string
		want  int
		in    []string // owner set forwarded
	}{
		{"team lead: only the leavers of the team", []string{p.Read, p.ReadTeam}, "?assignee_status=left", 200, []string{leaverInTeam}},
		{"all scope: every leaver of the company", []string{p.Read, p.ReadAll}, "?assignee_status=left", 200, []string{leaverElsewhere, leaverInTeam}},
		{"own scope: nobody", []string{p.Read}, "?assignee_status=left", 200, []string{}},
		{"inactive is no longer a value (ADR 0079)", []string{p.Read, p.ReadAll}, "?assignee_status=inactive", 400, nil},
		{"a value that is not a status", []string{p.Read}, "?assignee_status=gone", 400, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := &recordingLeadsRepo{}
			a := newH8App(repo)
			a.LeadTeam = directoryTeam{
				active: map[string]bool{self: true, report: true, leaverInTeam: false},
				under:  map[string][]string{self: {report, leaverInTeam}},
			}
			a.Directory = fakeDirectory{left: []string{leaverInTeam, leaverElsewhere}}
			rec := httptest.NewRecorder()
			claims := h8Claims(self, false)
			claims.Permissions = tc.perms
			handleListLeads(silentLog(), a).ServeHTTP(rec,
				httptest.NewRequestWithContext(h8Ctx(t.Context(), claims), http.MethodGet, "/api/v1/crm/leads"+tc.query, nil))
			if rec.Code != tc.want {
				t.Fatalf("%d %s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
			if tc.want != 200 {
				return
			}
			if len(tc.in) == 0 {
				if repo.calls != 0 {
					t.Fatalf("nobody to list, yet the repository was read: %+v", repo.last.Owner)
				}
				return
			}
			got := ownerSet(repo.last.Owner)
			slices.Sort(got)
			want := slices.Clone(tc.in)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("owner set = %v, want %v", got, want)
			}
		})
	}
}

// ADR 0076 L4: until a leaver's lead is reassigned, their reminders reach the nearest active
// manager. ?responsible=me lists the reminders that remind the caller plus those that remind a
// leaver the caller stands in for, inside the caller's scope.
func TestHandleListReminders_ResponsibleMeIncludesTheLeaversTheCallerStandsFor(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	self, myLeaver, otherLeaver, freshLeaver, tid := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	reminders := remindertest.NewFakeRepository()
	reminders.LeadAssignee = func(crmlead.ID) string { return myLeaver } // every lead sits with a leaver inside the caller's team
	leadID := crmlead.ID(uuid.NewString())
	for _, reminded := range []string{self, myLeaver, otherLeaver, freshLeaver} {
		rem, err := reminder.NewManualReminder(reminder.ID(uuid.NewString()), tenancy.ID(tid), leadID, reminded, self, now.Add(time.Hour), "", now)
		if err != nil {
			t.Fatal(err)
		}
		if reminded == myLeaver {
			// the custody projection (ADR 0076 H5, L4): the sweep wrote the leaver's nearest active manager
			if err := rem.StandInFor(self); err != nil {
				t.Fatal(err)
			}
		}
		if reminded == otherLeaver {
			if err := rem.StandInFor(uuid.NewString()); err != nil {
				t.Fatal(err)
			}
		}
		reminders.ByID[rem.ID()] = rem
	}
	// The projection serves myLeaver: one indexed read, no walk. No directory is wired at all, which
	// proves the read needs none (review G4 final I-4): the custody subscriber refreshes the
	// projection when a member leaves, so nothing is discovered at read time. freshLeaver's custody
	// has not been written (the event is in flight), so the manager sees it after the refresh.
	a := app.Application{
		Queries:  app.Queries{ListFollowUps: querytest.FollowUps(reminders, pinnedFollowUpNow, nil)},
		LeadTeam: directoryTeam{active: map[string]bool{self: true, myLeaver: false, freshLeaver: false}, under: map[string][]string{self: {myLeaver, freshLeaver}}},
	}
	for query, want := range map[string]int{
		"":                      4, // no narrowing beyond the lead scope: the lead is in scope, every reminder shows
		"?responsible=me":       2, // the caller's own and the one the projection names the caller for
		"?responsible=everyone": -1,
	} {
		claims := h8Claims(self, false)
		claims.TenantID, claims.Permissions = tid, []string{p.Read, p.ReadTeam}
		rec := httptest.NewRecorder()
		handleListReminders(silentLog(), a).ServeHTTP(rec, httptest.NewRequestWithContext(h8Ctx(t.Context(), claims), http.MethodGet, "/api/v1/crm/reminders"+query, nil))
		if want < 0 {
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%q: %d, want 400", query, rec.Code)
			}
			continue
		}
		var page struct {
			Items []struct {
				AssignedTo string `json:"assigned_to_membership_id"`
			} `json:"items"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &page) != nil || len(page.Items) != want {
			t.Errorf("%q: %d %s, want %d reminders", query, rec.Code, rec.Body.String(), want)
		}
		if want == 2 {
			for _, it := range page.Items {
				if it.AssignedTo == otherLeaver {
					t.Errorf("%q lists a reminder of a leaver someone else stands in for", query)
				}
			}
		}
	}
}

func TestHandleHandoverSummary(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	self, report, outsider := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for name, tc := range map[string]struct {
		perms  []string
		target string
		want   int
	}{
		"team lead, a report":                  {[]string{p.Read, p.ReadTeam}, report, 200},
		"team lead, a member outside the team": {[]string{p.Read, p.ReadTeam}, outsider, 403},
		"all scope, anyone":                    {[]string{p.Read, p.ReadAll}, outsider, 200},
		"own scope, someone else":              {[]string{p.Read}, report, 403},
		"no assignee":                          {[]string{p.Read, p.ReadAll}, "", 400},
		"an assignee that is not a uuid":       {[]string{p.Read, p.ReadAll}, "x", 400},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newH8App(&recordingLeadsRepo{})
			a.LeadTeam = teamOf{reports: []string{report}}
			h := &fakeHoldings{}
			a.Holdings = h
			claims := h8Claims(self, false)
			claims.Permissions = tc.perms
			target := "/api/v1/crm/leads/handover-summary"
			if tc.target != "" {
				target += "?assignee=" + tc.target
			}
			rec := httptest.NewRecorder()
			handleHandoverSummary(silentLog(), a).ServeHTTP(rec, httptest.NewRequestWithContext(h8Ctx(t.Context(), claims), http.MethodGet, target, nil))
			if rec.Code != tc.want {
				t.Fatalf("%d %s, want %d", rec.Code, rec.Body.String(), tc.want)
			}
			if tc.want != 200 {
				if h.got != "" {
					t.Error("the counts were read for a member outside the scope")
				}
				return
			}
			var out HandoverSummaryResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.AssigneeMembershipID != tc.target || out.LeadsByStage["new"] != 2 || out.PendingReminders != 3 {
				t.Fatalf("body %s (%v)", rec.Body.String(), err)
			}
			if !strings.EqualFold(h.got, tc.target) {
				t.Errorf("read the holdings of %q, want %q", h.got, tc.target)
			}
		})
	}
}

// pinnedFollowUpNow is the instant the follow-ups worklist tests read the due buckets at.
var pinnedFollowUpNow = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

// A follow-ups search that names more leads than a read may seek is a 400 search_too_broad, the answer of every search of the lists
// (receipts, payments, leads): the list framework's refusal, never a 422.
func TestHandleListReminders_ASearchOfTooManyLeadsIs400(t *testing.T) {
	t.Parallel()
	names := map[string]string{}
	for range cmdquery.MaxSearchedLeads + 20 {
		names[ids.NewV7().String()] = "Sharma"
	}
	a := app.Application{Queries: app.Queries{ListFollowUps: querytest.FollowUpsWith(remindertest.NewFakeRepository(), pinnedFollowUpNow, nil, querytest.Leads{Names: names}, nil)}}
	claims := h8Claims(uuid.NewString(), true)
	rec := httptest.NewRecorder()
	handleListReminders(silentLog(), a).ServeHTTP(rec, httptest.NewRequestWithContext(h8Ctx(t.Context(), claims), http.MethodGet, "/api/v1/crm/reminders?name=sharma", nil))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error":"search_too_broad"`) {
		t.Fatalf("%d %s, want 400 search_too_broad", rec.Code, rec.Body.String())
	}
}

// http_listleads_h8_test.go — focused white-box test for reviewer H8:
// when SelfFilter is active (caller LACKS crm.leads.read_all), a
// caller-supplied ?assignee=<other> MUST 403. Same-membership /
// absent assignee MUST flow through to the repository (200).

// recordingLeadsRepo records every ListPage call so the test can assert
// whether the handler short-circuited (recorded.calls == 0 on 403) or
// dispatched (recorded.calls == 1 on 200).
type recordingLeadsRepo struct {
	mu    sync.Mutex
	calls int
	last  crmlead.ListFilter
	sort  listquery.Sort
	err   error // what ListSorted answers, when set
	page  pagination.Page[crmlead.Listed]
}

func (r *recordingLeadsRepo) Add(context.Context, *crmlead.CrmLead) error { panic("unused") }
func (r *recordingLeadsRepo) AddMany(context.Context, tenancy.ID, []*crmlead.CrmLead) error {
	panic("unused")
}
func (r *recordingLeadsRepo) ListIDsBySourceKeys(context.Context, tenancy.ID, bulkimport.Kind, []string) (map[string]crmlead.Keyed, error) {
	panic("unused")
}
func (r *recordingLeadsRepo) GetByID(context.Context, tenancy.ID, crmlead.ID) (*crmlead.CrmLead, error) {
	panic("unused")
}
func (r *recordingLeadsRepo) GetBySourcePurchaseID(context.Context, tenancy.ID, string) (*crmlead.CrmLead, error) {
	panic("unused")
}
func (r *recordingLeadsRepo) UpdateByID(context.Context, tenancy.ID, crmlead.ID, func(*crmlead.CrmLead) (bool, error)) error {
	panic("unused")
}
func (r *recordingLeadsRepo) ListPage(context.Context, tenancy.ID, crmlead.ListFilter, pagination.Cursor, int) (pagination.Page[*crmlead.CrmLead], error) {
	panic("unused")
}
func (r *recordingLeadsRepo) GetListed(context.Context, tenancy.ID, crmlead.ID) (crmlead.Listed, error) {
	panic("unused")
}
func (r *recordingLeadsRepo) ListSorted(_ context.Context, _ tenancy.ID, f crmlead.ListFilter, s listquery.Sort, _ pagination.Cursor, _ int) (pagination.Page[crmlead.Listed], error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.last, r.sort = f, s
	return r.page, r.err
}

func (r *recordingLeadsRepo) CountCapped(_ context.Context, _ tenancy.ID, f crmlead.ListFilter, _ int) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = f
	return len(r.page.Items), r.err
}

func silentLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newH8App(repo *recordingLeadsRepo) app.Application {
	return app.Application{
		Commands: app.Commands{},
		Queries: app.Queries{
			ListLeads: cmdquery.NewListLeadsHandler(repo, nil, fixedBusinessDay{}, func() time.Time { return time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC) }),
			GetLead:   cmdquery.NewGetLeadHandler(repo),
		},
	}
}

// h8Claims builds a minimally-populated *jwt.Claims for the
// authenticated context used by the ListLeads handler. The handler
// only reads IsPlatform / IsSuperUser / Permissions / MembershipID.
func h8Claims(membershipID string, hasReadAll bool) *jwt.Claims {
	perms := []string{}
	if hasReadAll {
		perms = append(perms, permission.IdentityPermissions.Crm.Leads.ReadAll)
	}
	return &jwt.Claims{
		MembershipID: membershipID,
		TenantID:     uuid.NewString(),
		TenantSlug:   "acme",
		Permissions:  perms,
	}
}

// h8Ctx wraps ctx with both the authn claims (production middleware
// runs this) AND the tenancy ID (production middleware also binds
// this from claims.TenantID). The handler reads tenant via
// tenancy.FromContext per ADR 0062.
func h8Ctx(ctx context.Context, claims *jwt.Claims) context.Context {
	ctx = authn.WithClaims(ctx, claims)
	ctx = tenancy.WithID(ctx, tenancy.ID(claims.TenantID))
	return ctx
}

// An owner the caller's scope does not hold is an empty page and no read (member ids are not records: no
// 403, no 404); the caller's own id, and any id for an all-scope reader, reach the repository.
func TestHandleListLeads_OwnerNarrowsTheScopeNeverWidensIt(t *testing.T) {
	t.Parallel()
	self, other := uuid.NewString(), uuid.NewString()
	tests := []struct {
		name      string
		readAll   bool
		query     string
		wantCalls int
		wantOwner crmlead.OwnerFilter
	}{
		{"own scope, another's book", false, "owner=" + other, 0, crmlead.OwnerFilter{}},
		{"own scope, own id", false, "owner=" + self, 1, crmlead.OwnerFilter{Restricted: true, Members: []string{self}}},
		{"own scope, nothing asked", false, "", 1, crmlead.OwnerFilter{Restricted: true, Members: []string{self}}},
		{"all scope, nothing asked", true, "", 1, crmlead.OwnerFilter{}},
		{"all scope, another's book", true, "owner=" + other, 1, crmlead.OwnerFilter{Restricted: true, Members: []string{other}}},
		{"all scope, the pool", true, "owner=none", 1, crmlead.OwnerFilter{Restricted: true, Members: []string{}, Pool: true}},
		{"own scope, the pool", false, "owner=none", 0, crmlead.OwnerFilter{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := &recordingLeadsRepo{}
			rec := httptest.NewRecorder()
			handleListLeads(silentLog(), newH8App(repo)).ServeHTTP(rec, httptest.NewRequestWithContext(
				h8Ctx(t.Context(), h8Claims(self, tc.readAll)), http.MethodGet, "/api/v1/crm/leads?"+tc.query, nil))
			if rec.Code != http.StatusOK || repo.calls != tc.wantCalls {
				t.Fatalf("%d %s, repo calls %d, want 200 and %d", rec.Code, rec.Body.String(), repo.calls, tc.wantCalls)
			}
			if tc.wantCalls == 1 && cmp.Diff(tc.wantOwner, repo.last.Owner) != "" {
				t.Fatalf("owner filter = %+v, want %+v", repo.last.Owner, tc.wantOwner)
			}
		})
	}
}

// The old owner params are refused loudly (pre-launch rename, one commit): a stale caller fails, never
// silently lists everything.
func TestHandleListLeads_AssigneeAndUnassignedAreRefused(t *testing.T) {
	t.Parallel()
	for _, q := range []string{"assignee=" + uuid.NewString(), "unassigned=true", "unassigned=false"} {
		repo := &recordingLeadsRepo{}
		rec := httptest.NewRecorder()
		handleListLeads(silentLog(), newH8App(repo)).ServeHTTP(rec, httptest.NewRequestWithContext(
			h8Ctx(t.Context(), h8Claims(uuid.NewString(), true)), http.MethodGet, "/api/v1/crm/leads?"+q, nil))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error":"invalid_filter"`) || repo.calls != 0 {
			t.Fatalf("%s: %d %s (repo calls %d), want 400 invalid_filter", q, rec.Code, rec.Body.String(), repo.calls)
		}
	}
}

// operatorClaims builds a platform-tenant member (is_platform + platform slug
// anchor) holding exactly perms; super lifts it to a super user.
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

// Platform-tenant membership is not scope authority: a zero-permission platform member is narrowed to
// their own caseload exactly like any tenant member, while a super user and an operator holding
// platform.tenants.view are not narrowed.
func TestHandleListLeads_PlatformMemberNarrowing(t *testing.T) {
	t.Parallel()
	view := permission.IdentityPermissions.Platform.TenantsView
	tests := []struct {
		name     string
		claims   func(self string) *jwt.Claims
		wantSelf bool // the repository got the caller's own book only
	}{
		{"zero-permission platform member is narrowed", func(m string) *jwt.Claims { return operatorClaims(m, false) }, true},
		{"super user is not narrowed", func(m string) *jwt.Claims { return operatorClaims(m, true) }, false},
		{"operator with platform.tenants.view is not narrowed", func(m string) *jwt.Claims { return operatorClaims(m, false, view) }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			self := uuid.NewString()
			repo := &recordingLeadsRepo{}
			rec := httptest.NewRecorder()
			handleListLeads(silentLog(), newH8App(repo)).ServeHTTP(rec, httptest.NewRequestWithContext(h8Ctx(t.Context(), tc.claims(self)), http.MethodGet, "/api/v1/crm/leads", nil))
			if rec.Code != http.StatusOK || repo.calls != 1 {
				t.Fatalf("plain list: %d %s (repo calls %d)", rec.Code, rec.Body.String(), repo.calls)
			}
			narrowed := repo.last.Owner.Restricted && slices.Equal(repo.last.Owner.Members, []string{self})
			if narrowed != tc.wantSelf {
				t.Fatalf("owner filter = %+v, narrowed=%v, want narrowed=%v", repo.last.Owner, narrowed, tc.wantSelf)
			}
		})
	}
}

// fixedBusinessDay is a company on UTC+5:30.
type fixedBusinessDay struct{}

func (fixedBusinessDay) OffsetMinutes(context.Context, tenancy.ID) (int, error) { return 330, nil }

// ownerSet is the member set a list was narrowed to, "" standing for the unassigned pool; nil is
// not narrowed.
func ownerSet(o crmlead.OwnerFilter) []string {
	if !o.Restricted {
		return nil
	}
	out := append([]string{}, o.Members...)
	if o.Pool {
		out = append(out, "")
	}
	return out
}

// A name search under a sort other than the name sorts is a walk like any other (LIST SCAN BUDGET): a read that spent its budget before the page filled
// answers 200 with the short, even empty, page it has, has_more true and a cursor to continue from, never a refusal (the 400 search_too_broad a name
// that started too many leads was answered is gone) and never a 500.
func TestHandleListLeads_AShortPageIsAnswered200WithItsCursor(t *testing.T) {
	t.Parallel()
	repo := &recordingLeadsRepo{page: pagination.Page[crmlead.Listed]{HasMore: true, NextCursor: "sealed-cursor"}}
	rec := httptest.NewRecorder()
	handleListLeads(silentLog(), newH8App(repo)).ServeHTTP(rec, httptest.NewRequestWithContext(
		h8Ctx(t.Context(), h8Claims(uuid.NewString(), true)), http.MethodGet, "/api/v1/crm/leads?name=an&sort=created:desc", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"has_more":true`) || !strings.Contains(body, `"next_cursor":"sealed-cursor"`) || !strings.Contains(body, `"items":[]`) {
		t.Fatalf("%d %s, want 200 with an empty page, has_more and the cursor", rec.Code, body)
	}
}

// http_listleads_pool_source_test.go — LB-1 (the unassigned pool as a list filter) and LB-2 (where a
// lead came from) at the list handler: what reaches the repository and what the caller is told.

// poolClaims is a caller holding only the named crm.leads permissions.
func poolClaims(perms ...string) *jwt.Claims {
	return &jwt.Claims{MembershipID: uuid.NewString(), TenantID: uuid.NewString(), TenantSlug: "acme", Permissions: perms}
}

func listLeadsWith(t *testing.T, claims *jwt.Claims, rawQuery string) (*httptest.ResponseRecorder, *recordingLeadsRepo) {
	t.Helper()
	repo := &recordingLeadsRepo{}
	req := httptest.NewRequestWithContext(h8Ctx(t.Context(), claims), http.MethodGet, "/api/v1/crm/leads?"+rawQuery, nil)
	rec := httptest.NewRecorder()
	handleListLeads(silentLog(), newH8App(repo)).ServeHTTP(rec, req)
	return rec, repo
}

func TestListLeads_UnassignedPool(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	cases := []struct {
		name      string
		perms     []string
		query     string
		status    int
		code      string
		wantCalls int
		wantPool  bool
	}{
		{name: "the pool holder lists the pool", perms: []string{p.ReadUnassigned}, query: "owner=none", status: 200, wantCalls: 1, wantPool: true},
		{name: "an all-scope reader lists the pool", perms: []string{p.ReadAll}, query: "owner=none", status: 200, wantCalls: 1, wantPool: true},
		{name: "without the pool permission the filter finds nothing and reads nothing", perms: nil, query: "owner=none", status: 200, wantCalls: 0},
		{name: "the old unassigned param is refused", perms: []string{p.ReadAll}, query: "unassigned=true", status: 400, code: "invalid_filter"},
		{name: "not combinable with the handover queue", perms: []string{p.ReadAll}, query: "owner=none&assignee_status=left", status: 400, code: "invalid_filter"},
		{name: "an owner that is not an id", perms: []string{p.ReadAll}, query: "owner=maybe", status: 400, code: "invalid_filter"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, repo := listLeadsWith(t, poolClaims(tc.perms...), tc.query)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Equal(t, tc.wantCalls, repo.calls)
			if tc.code != "" {
				require.Contains(t, rec.Body.String(), `"error":"`+tc.code+`"`)
			}
			if tc.wantCalls == 1 {
				require.Equal(t, tc.wantPool, repo.last.Owner.Restricted && repo.last.Owner.Pool && len(repo.last.Owner.Members) == 0)
			}
		})
	}
}

// ?handover= is the id of the handover (or bulk call) whose leads to list: a UUID, never with the pool.
func TestListLeads_HandoverFilter(t *testing.T) {
	t.Parallel()
	all := poolClaims(permission.IdentityPermissions.Crm.Leads.ReadAll)
	batch := uuid.NewString()
	rec, repo := listLeadsWith(t, all, "handover="+batch)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.Equal(t, batch, repo.last.BatchID)
	for _, q := range []string{"handover=not-a-uuid", "handover=" + batch + "&owner=none"} {
		rec, repo := listLeadsWith(t, all, q)
		require.Equal(t, 400, rec.Code, q)
		require.Contains(t, rec.Body.String(), `"error":"invalid_filter"`)
		require.Zero(t, repo.calls)
	}
}

func TestListLeads_SourceFilter(t *testing.T) {
	t.Parallel()
	all := poolClaims(permission.IdentityPermissions.Crm.Leads.ReadAll)
	for _, src := range []string{"purchased", "manual", "imported"} {
		rec, repo := listLeadsWith(t, all, "source="+src)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		require.Equal(t, []crmlead.Source{crmlead.Source(src)}, repo.last.Sources)
	}
	rec, repo := listLeadsWith(t, all, "source=bought")
	require.Equal(t, 400, rec.Code)
	require.Contains(t, rec.Body.String(), `"error":"invalid_filter"`)
	require.Zero(t, repo.calls)
}

// ?missing= names one customer gap (crmlead.GapFields): the converted leads that lack it.
func TestListLeads_MissingParam(t *testing.T) {
	t.Parallel()
	all := poolClaims(permission.IdentityPermissions.Crm.Leads.ReadAll)
	for _, field := range crmlead.GapFields() {
		rec, repo := listLeadsWith(t, all, "missing="+field)
		require.Equal(t, 200, rec.Code, rec.Body.String())
		require.Equal(t, field, repo.last.Missing)
	}
	rec, repo := listLeadsWith(t, all, "missing=gstin")
	require.Equal(t, 400, rec.Code)
	require.Contains(t, rec.Body.String(), `"error":"invalid_missing_filter"`)
	require.Zero(t, repo.calls)
}

// teamOf answers the TeamReader port: the member and the listed reports.
type teamOf struct{ reports []string }

func (t teamOf) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{{ID: id}}
	for _, r := range t.reports {
		out = append(out, hierarchy.Node{ID: r, Depth: 1})
	}
	return out, nil
}

// brokenTeam is a hierarchy reader whose database is down.
type brokenTeam struct{}

func (brokenTeam) Subtree(context.Context, tenancy.ID, string) ([]hierarchy.Node, error) {
	return nil, errors.New("hierarchy: connection refused")
}

// N-5 (final review): a scope that cannot be resolved is a 500 with an ERROR log, in CRM as in
// Orders; it used to become "restricted to nobody" and showed a Team Lead an empty list and a
// 404 on every lead with nothing in the log.
func TestAssigneeScopeFailure_AnswersInternalErrorAndLogs(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	self := uuid.NewString()
	claims := &jwt.Claims{MembershipID: self, TenantID: uuid.NewString(), TenantSlug: "acme", Permissions: []string{p.Read, p.ReadTeam}}
	for name, tc := range map[string]struct {
		handler func(*slog.Logger, app.Application) http.Handler
		target  string
	}{
		"list":               {handleListLeads, "/api/v1/crm/leads"},
		"get":                {handleGetLead, "/api/v1/crm/leads/" + uuid.NewString()},
		"list reminders":     {handleListReminders, "/api/v1/crm/reminders"},
		"mark reminder sent": {handleMarkReminderSent, "/api/v1/crm/reminders/" + uuid.NewString() + "/sent"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := &bytes.Buffer{}
			a := newH8App(&recordingLeadsRepo{})
			a.LeadTeam = brokenTeam{}
			method := http.MethodGet
			if name == "mark reminder sent" {
				method = http.MethodPost
			}
			req := httptest.NewRequestWithContext(h8Ctx(t.Context(), claims), method, tc.target, nil)
			if id := strings.TrimPrefix(tc.target, "/api/v1/crm/leads/"); id != tc.target {
				req.SetPathValue("leadId", id)
			}
			if strings.Contains(tc.target, "/reminders/") {
				req.SetPathValue("reminderId", strings.Split(tc.target, "/")[5])
			}
			rec := httptest.NewRecorder()
			tc.handler(slog.New(slog.NewTextHandler(logs, nil)), a).ServeHTTP(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status %d %s, want 500", rec.Code, rec.Body.String())
			}
			if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "scope") {
				t.Fatalf("no ERROR log naming the scope: %q", logs.String())
			}
		})
	}
}

// ADR 0075: crm.leads.read_team widens the caller's own caseload to their reporting
// hierarchy's; everything else about the narrowing (403 on a probe outside it) stays.
func TestHandleListLeads_TeamScopeNarrowsToTheHierarchy(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	self, report, outsider := uuid.NewString(), uuid.NewString(), uuid.NewString()
	claims := func(perms ...string) *jwt.Claims {
		return &jwt.Claims{MembershipID: self, TenantID: uuid.NewString(), TenantSlug: "acme", Permissions: perms}
	}
	tests := []struct {
		name        string
		perms       []string
		query       string
		wantStatus  int
		wantMembers []string // owner set forwarded; nil = not narrowed
	}{
		{"own caseload without a scope permission", []string{p.Read}, "", http.StatusOK, []string{self}},
		{"team: own plus reports", []string{p.Read, p.ReadTeam}, "", http.StatusOK, []string{self, report}},
		{"team: ?owner=a report narrows to it", []string{p.Read, p.ReadTeam}, "?owner=" + report, http.StatusOK, []string{report}},
		{"team: ?owner=someone outside the team is an empty page", []string{p.Read, p.ReadTeam}, "?owner=" + outsider, http.StatusOK, []string{}},
		{"all: not narrowed", []string{p.Read, p.ReadAll}, "", http.StatusOK, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := &recordingLeadsRepo{}
			a := newH8App(repo)
			a.LeadTeam = teamOf{reports: []string{report}}
			rec := httptest.NewRecorder()
			handleListLeads(silentLog(), a).ServeHTTP(rec,
				httptest.NewRequestWithContext(h8Ctx(t.Context(), claims(tc.perms...)), http.MethodGet, "/api/v1/crm/leads"+tc.query, nil))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status %d %s, want %d", rec.Code, rec.Body.String(), tc.wantStatus)
			}
			if tc.wantStatus != http.StatusOK {
				return
			}
			got := ownerSet(repo.last.Owner)
			slices.Sort(got)
			want := slices.Clone(tc.wantMembers)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("owner set forwarded = %v, want %v", got, want)
			}
		})
	}
}

// ADR 0076 V5: crm.leads.read_unassigned adds the unassigned pool (the "" assignee) to the scope
// the list forwards; without it the pool stays invisible.
func TestHandleListLeads_UnassignedPoolFollowsReadUnassigned(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	self, report := uuid.NewString(), uuid.NewString()
	tests := []struct {
		name  string
		perms []string
		want  []string
	}{
		{"own + pool", []string{p.Read, p.ReadUnassigned}, []string{"", self}},
		{"team + pool", []string{p.Read, p.ReadTeam, p.ReadUnassigned}, []string{"", self, report}},
		{"team without pool", []string{p.Read, p.ReadTeam}, []string{self, report}},
		{"all: not narrowed", []string{p.Read, p.ReadAll}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := &recordingLeadsRepo{}
			a := newH8App(repo)
			a.LeadTeam = teamOf{reports: []string{report}}
			claims := &jwt.Claims{MembershipID: self, TenantID: uuid.NewString(), TenantSlug: "acme", Permissions: tc.perms}
			rec := httptest.NewRecorder()
			handleListLeads(silentLog(), a).ServeHTTP(rec,
				httptest.NewRequestWithContext(h8Ctx(t.Context(), claims), http.MethodGet, "/api/v1/crm/leads", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d %s", rec.Code, rec.Body.String())
			}
			got := ownerSet(repo.last.Owner)
			slices.Sort(got)
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("owner set = %q, want %q", got, want)
			}
		})
	}
}

// What each filter param becomes at the repository, and which values the shared grammar refuses.
func TestParseListFilter_W3(t *testing.T) {
	t.Parallel()
	all := poolClaims(permission.IdentityPermissions.Crm.Leads.ReadAll)
	// 2026-12-17 09:00 UTC is 14:30 on the company's business day (+330): its civil date is the 17th
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC).Add(-330 * time.Minute) }

	accepted := []struct {
		name, query string
		check       func(t *testing.T, f crmlead.ListFilter)
	}{
		{"repeatable stages", "stage=new&stage=contacted", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, []crmlead.Stage{crmlead.StageNew, crmlead.StageContacted}, f.Stages)
		}},
		{"the most cities a list reads one at a time", cityQuery(crmlead.MaxCityFilter), func(t *testing.T, f crmlead.ListFilter) {
			require.Len(t, f.Cities, crmlead.MaxCityFilter)
		}},
		{"one city in other spellings is one city (its key: lower case, trimmed)", "city=Pune&city=pune&city=%20PUNE%20&city=Nashik", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, []string{"pune", "nashik"}, f.Cities)
		}},
		{"the most cities, each asked in two spellings", cityQuery(crmlead.MaxCityFilter) + "&" + strings.ToUpper(cityQuery(crmlead.MaxCityFilter)), func(t *testing.T, f crmlead.ListFilter) {
			require.Len(t, f.Cities, crmlead.MaxCityFilter)
		}},
		{"temperatures", "temperature=hot", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, []crmlead.Temperature{crmlead.TemperatureHot}, f.Temperatures)
		}},
		{"place filters", "city=Pune&district=Pune&state=27&pincode=411001", func(t *testing.T, f crmlead.ListFilter) {
			require.Len(t, f.Cities, 1)
			require.Equal(t, []string{"27"}, f.States)
			require.Equal(t, []string{"411001"}, f.Pincodes)
		}},
		{"ten digits are an exact phone", "phone=98765%2043210", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, "9876543210", f.PhoneExact)
			require.Empty(t, f.PhonePrefix)
		}},
		{"fewer digits are a phone prefix", "phone=98765", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, "98765", f.PhonePrefix)
			require.Empty(t, f.PhoneExact)
		}},
		{"gstin", "gstin=27AAPFU0939F1ZV", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, "27AAPFU0939F1ZV", f.GSTIN)
		}},
		{"created dates are inclusive civil days on the business day", "created_from=2026-12-01&created_to=2026-12-03", func(t *testing.T, f crmlead.ListFilter) {
			require.NotNil(t, f.Created.From)
			require.NotNil(t, f.Created.To)
			require.True(t, f.Created.From.Equal(day(1)), "from %s", f.Created.From)
			require.True(t, f.Created.To.Equal(day(4)), "to %s (the day after: exclusive)", f.Created.To)
		}},
		{"follow-up today", "follow_up=today", func(t *testing.T, f crmlead.ListFilter) {
			require.True(t, f.FollowUp.From.Equal(day(17)))
			require.True(t, f.FollowUp.To.Equal(day(18)))
		}},
		{"no follow-up", "follow_up=none", func(t *testing.T, f crmlead.ListFilter) { require.True(t, f.NoFollowUp) }},
		{"flags", "has_phone=true&has_gst=true&has_drug_licence=false", func(t *testing.T, f crmlead.ListFilter) {
			require.True(t, f.HasPhone)
			require.True(t, f.HasGST)
			require.False(t, f.HasDrugLicence)
		}},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, repo := listLeadsWith(t, all, tc.query)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, 1, repo.calls)
			if tc.check != nil {
				tc.check(t, repo.last)
			}
		})
	}

	refused := []struct{ name, query, code string }{
		{"a stage nobody has", "stage=gone", "invalid_filter"},
		{"a pincode that is not six digits", "pincode=4110", "invalid_filter"},
		{"a state that is not a GST code", "state=99", "invalid_filter"},
		{"a phone that is not digits", "phone=abc", "invalid_filter"},
		{"a gstin of the wrong length", "gstin=27AAPFU", "search_query_too_short"},
		{"two searches at once", "name=sha&phone=98765", "invalid_filter"},
		{"a date that is not a date", "created_from=yesterday", "invalid_created_from"},
		{"a range that ends before it starts", "created_from=2026-12-03&created_to=2026-12-01", "invalid_created_range"},
		{"a follow-up bucket nobody offers", "follow_up=soon", "invalid_filter"},
		{"a flag that is not a boolean", "has_phone=maybe", "invalid_filter"},
		{"a sort nobody offers", "sort=city:asc", "invalid_sort"},
		{"the pool offers only created:desc", "owner=none&sort=name:asc", "sort_not_offered"},
		{"more cities than a list reads one at a time", cityQuery(crmlead.MaxCityFilter + 1), "too_many_values"},
	}
	for _, tc := range refused {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			t.Parallel()
			rec, repo := listLeadsWith(t, all, tc.query)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), `"error":"`+tc.code+`"`)
			require.Zero(t, repo.calls)
		})
	}
}

// A cursor belongs to the sort that issued it.
func TestListLeads_CursorOfAnotherSortIsRefused(t *testing.T) {
	t.Parallel()
	all := poolClaims(permission.IdentityPermissions.Crm.Leads.ReadAll)
	rec, repo := listLeadsWith(t, all, "sort=created:desc&cursor=bm90LWEtY3Vyc29y")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), `"error":"invalid_cursor"`)
	require.Zero(t, repo.calls)
}

// cityQuery is n distinct city filters.
func cityQuery(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = "city=city" + strconv.Itoa(i)
	}
	return strings.Join(parts, "&")
}

// The export asks through the list's own parser: a probe the list refuses is refused the same way.
func TestListLeadsRequest_RefusesTheAssigneeProbe(t *testing.T) {
	t.Parallel()
	member := uuid.NewString()
	for _, q := range []string{"assignee=" + member, "unassigned=true", "owner=urn:uuid:" + member, "sort=city:asc", "name=a&phone=98000"} {
		repo := &recordingLeadsRepo{}
		a := newH8App(repo)
		export := leadsExport(silentLog(), a, nil).Handler(tablehttp.NewExporter(silentLog(), time.Now), unstored{})
		var answers []string
		for _, h := range []struct {
			method, path string
			handler      http.Handler
		}{
			{http.MethodGet, "/api/v1/crm/leads?", handleListLeads(silentLog(), a)},
			{http.MethodPost, "/api/v1/crm/leads/export?format=csv&", export},
		} {
			rec := httptest.NewRecorder()
			h.handler.ServeHTTP(rec, httptest.NewRequestWithContext(h8Ctx(t.Context(), h8Claims(uuid.NewString(), true)), h.method, h.path+q, http.NoBody))
			require.Equal(t, http.StatusBadRequest, rec.Code, "%s %s: %s", h.method, q, rec.Body.String())
			var body struct {
				Error string `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			answers = append(answers, body.Error)
		}
		require.Equal(t, answers[0], answers[1], q)
		require.Zero(t, repo.calls, q)
	}
}

type unstored struct{}

func (unstored) Request(context.Context, string, string, tablehttp.Format, url.Values) (string, error) {
	return "", errors.New("a refused ask must not be stored")
}
