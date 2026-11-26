package ports

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

// teamOf answers leadscope.TeamReader: the member and the listed reports.
type teamOf struct{ reports []string }

func (t teamOf) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	out := []hierarchy.Node{{ID: id, Active: true}}
	for _, r := range t.reports {
		out = append(out, hierarchy.Node{ID: r, Active: true, Depth: 1})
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
		wantMembers []string // SelfFilter forwarded; nil = not narrowed
	}{
		{"own caseload without a scope permission", []string{p.Read}, "", http.StatusOK, []string{self}},
		{"team: own plus reports", []string{p.Read, p.ReadTeam}, "", http.StatusOK, []string{self, report}},
		{"team: ?assignee=a report is allowed", []string{p.Read, p.ReadTeam}, "?assignee=" + report, http.StatusOK, []string{self, report}},
		{"team: ?assignee=someone outside the team is a 403", []string{p.Read, p.ReadTeam}, "?assignee=" + outsider, http.StatusForbidden, nil},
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
			got := slices.Clone(repo.last.SelfFilter)
			slices.Sort(got)
			want := slices.Clone(tc.wantMembers)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("SelfFilter forwarded = %v, want %v", got, want)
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
			got := slices.Clone(repo.last.SelfFilter)
			slices.Sort(got)
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("SelfFilter = %q, want %q", got, want)
			}
		})
	}
}
