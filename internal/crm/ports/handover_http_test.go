package ports

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// fakeDirectory answers the company's inactive members and each member's effective manager.
type fakeDirectory struct {
	inactive []string
	manager  map[string]string
}

func (d fakeDirectory) InactiveMemberIDs(context.Context, tenancy.ID) ([]string, error) {
	return slices.Clone(d.inactive), nil
}

func (d fakeDirectory) EffectiveManager(_ context.Context, _ tenancy.ID, member string) (string, error) {
	return d.manager[member], nil
}

type fakeHoldings struct{ got string }

func (f *fakeHoldings) HoldingsOf(_ context.Context, _ tenant.ID, member string) (crmlead.Holdings, error) {
	f.got = member
	return crmlead.Holdings{LeadsByStage: map[string]int{"new": 2, "converted": 1}, PendingReminders: 3}, nil
}

// ADR 0076 section 5.1: GET /crm/leads?assignee_status=inactive is the handover queue, the leads
// held by members who have left, within the caller's scope: the company's inactive members for an
// all-scope caller, the inactive members of the team for a team lead, none for anyone else.
func TestHandleListLeads_HandoverQueueIsTheInactiveMembersInScope(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Crm.Leads
	self, report, leaverInTeam, leaverElsewhere := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	tests := []struct {
		name  string
		perms []string
		query string
		want  int
		in    []string // AssigneeIn forwarded
	}{
		{"team lead: only the leavers of the team", []string{p.Read, p.ReadTeam}, "?assignee_status=inactive", 200, []string{leaverInTeam}},
		{"all scope: every leaver of the company", []string{p.Read, p.ReadAll}, "?assignee_status=inactive", 200, []string{leaverElsewhere, leaverInTeam}},
		{"own scope: nobody", []string{p.Read}, "?assignee_status=inactive", 200, []string{}},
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
			a.Directory = fakeDirectory{inactive: []string{leaverInTeam, leaverElsewhere}}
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
			got := slices.Clone(repo.last.AssigneeIn)
			slices.Sort(got)
			want := slices.Clone(tc.in)
			slices.Sort(want)
			if got == nil || !slices.Equal(got, want) {
				t.Fatalf("AssigneeIn = %v, want %v", got, want)
			}
		})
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
