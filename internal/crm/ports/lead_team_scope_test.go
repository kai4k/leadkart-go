package ports

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

// teamOf answers leadscope.TeamReader: the member and the listed reports.
type teamOf struct{ reports []string }

func (t teamOf) ListSubordinateMembershipIDs(_ context.Context, _ tenancy.ID, id string) ([]string, error) {
	return append([]string{id}, t.reports...), nil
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
