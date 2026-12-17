package ports

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/query/querytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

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

func (f *fakeHoldings) HoldingsOf(_ context.Context, _ tenant.ID, member string) (crmlead.Holdings, error) {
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
		rem, err := reminder.NewManualReminder(reminder.ID(uuid.NewString()), tenant.ID(tid), leadID, reminded, self, now.Add(time.Hour), "", now)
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
