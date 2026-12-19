package ports

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// recordingWorkItems implements only ListPage; the embedded nil Repository
// panics on any other call, so the test also proves nothing else is reached.
type recordingWorkItems struct {
	workitem.Repository
	mu    sync.Mutex
	calls int
	last  workitem.ListFilter
}

func (r *recordingWorkItems) ListPage(_ context.Context, _ tenant.ID, f workitem.ListFilter, _ pagination.Cursor, _ int) (pagination.Page[*workitem.WorkItem], error) {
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
