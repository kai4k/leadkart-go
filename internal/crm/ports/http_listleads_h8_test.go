// http_listleads_h8_test.go — focused white-box test for reviewer H8:
// when SelfFilter is active (caller LACKS crm.leads.read_all), a
// caller-supplied ?assignee=<other> MUST 403. Same-membership /
// absent assignee MUST flow through to the repository (200).

package ports

import (
	"context"
	"encoding/json"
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
	"github.com/leadkart/leadkart-go/internal/crm/app"
	cmdquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// recordingLeadsRepo records every ListPage call so the test can assert
// whether the handler short-circuited (recorded.calls == 0 on 403) or
// dispatched (recorded.calls == 1 on 200).
type recordingLeadsRepo struct {
	mu    sync.Mutex
	calls int
	last  crmlead.ListFilter
}

func (r *recordingLeadsRepo) Add(context.Context, *crmlead.CrmLead) error { panic("unused") }
func (r *recordingLeadsRepo) AddMany(context.Context, tenant.ID, []*crmlead.CrmLead) error {
	panic("unused")
}
func (r *recordingLeadsRepo) ListIDsBySourceKeys(context.Context, tenant.ID, []string) (map[string]crmlead.Keyed, error) {
	panic("unused")
}
func (r *recordingLeadsRepo) GetByID(context.Context, tenant.ID, crmlead.ID) (*crmlead.CrmLead, error) {
	panic("unused")
}
func (r *recordingLeadsRepo) GetBySourcePurchaseID(context.Context, tenant.ID, string) (*crmlead.CrmLead, error) {
	panic("unused")
}
func (r *recordingLeadsRepo) UpdateByID(context.Context, tenant.ID, crmlead.ID, func(*crmlead.CrmLead) (bool, error)) error {
	panic("unused")
}
func (r *recordingLeadsRepo) ListPage(_ context.Context, _ tenant.ID, f crmlead.ListFilter, _ pagination.Cursor, _ int) (pagination.Page[*crmlead.CrmLead], error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.last = f
	return pagination.Page[*crmlead.CrmLead]{}, nil
}

func silentLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newH8App(repo *recordingLeadsRepo) app.Application {
	return app.Application{
		Commands: app.Commands{},
		Queries: app.Queries{
			ListLeads: cmdquery.NewListLeadsHandler(repo),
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

// TestHandleListLeads_H8_SelfFilterWithOtherAssignee_403 pins the H8
// fix: a caller lacking read_all who passes ?assignee=<other> MUST
// 403, NOT silently get an empty page from the SQL AND-intersection.
func TestHandleListLeads_H8_SelfFilterWithOtherAssignee_403(t *testing.T) {
	t.Parallel()
	repo := &recordingLeadsRepo{}
	a := newH8App(repo)
	h := handleListLeads(silentLog(), a)

	selfMembership := uuid.NewString()
	otherMembership := uuid.NewString()

	req := httptest.NewRequestWithContext(
		h8Ctx(t.Context(), h8Claims(selfMembership, false /*hasReadAll*/)),
		http.MethodGet, "/api/v1/crm/leads?assignee="+otherMembership, nil,
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status: got %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	if repo.calls != 0 {
		t.Fatalf("repository invoked despite 403 short-circuit: calls=%d", repo.calls)
	}
	var er errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if er.Error != errCodeForbidden {
		t.Fatalf("error code: got %q, want %q", er.Error, errCodeForbidden)
	}
}

// TestHandleListLeads_H8_SelfFilterWithSelfAssignee_200 covers the
// harmless case: ?assignee=<self> when SelfFilter active. Same value
// in both predicates; SQL collapses. Handler MUST dispatch.
func TestHandleListLeads_H8_SelfFilterWithSelfAssignee_200(t *testing.T) {
	t.Parallel()
	repo := &recordingLeadsRepo{}
	a := newH8App(repo)
	h := handleListLeads(silentLog(), a)

	selfMembership := uuid.NewString()

	req := httptest.NewRequestWithContext(
		h8Ctx(t.Context(), h8Claims(selfMembership, false /*hasReadAll*/)),
		http.MethodGet, "/api/v1/crm/leads?assignee="+selfMembership, nil,
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if repo.calls != 1 {
		t.Fatalf("repository call count: got %d, want 1", repo.calls)
	}
}

// TestHandleListLeads_H8_ReadAllBypassesGate covers the platform-tier
// case: caller HAS crm.leads.read_all, ?assignee=<other> is legitimate
// (e.g. manager filters a teammate's caseload). MUST dispatch (200).
func TestHandleListLeads_H8_ReadAllBypassesGate(t *testing.T) {
	t.Parallel()
	repo := &recordingLeadsRepo{}
	a := newH8App(repo)
	h := handleListLeads(silentLog(), a)

	selfMembership := uuid.NewString()
	otherMembership := uuid.NewString()

	req := httptest.NewRequestWithContext(
		h8Ctx(t.Context(), h8Claims(selfMembership, true /*hasReadAll*/)),
		http.MethodGet, "/api/v1/crm/leads?assignee="+otherMembership, nil,
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if repo.calls != 1 {
		t.Fatalf("repository call count: got %d, want 1", repo.calls)
	}
	if repo.last.AssigneeMembershipID != otherMembership {
		t.Fatalf("assignee filter forwarded: got %q, want %q",
			repo.last.AssigneeMembershipID, otherMembership)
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

// Platform-tenant membership is not scope authority: a zero-permission platform
// member is narrowed to their own caseload exactly like any tenant member
// (probing another assignee is 403), while a super user and an operator holding
// platform.tenants.view are not narrowed.
func TestHandleListLeads_PlatformMemberNarrowing(t *testing.T) {
	t.Parallel()
	view := permission.IdentityPermissions.Platform.TenantsView
	other := uuid.NewString()
	tests := []struct {
		name         string
		claims       func(self string) *jwt.Claims
		wantSelf     bool // SelfFilter forwarded to the repository
		probeOther   int  // status for ?assignee=<other>
		probeOtherOK bool // repository reached
	}{
		{"zero-permission platform member is narrowed", func(m string) *jwt.Claims { return operatorClaims(m, false) }, true, http.StatusForbidden, false},
		{"super user is not narrowed", func(m string) *jwt.Claims { return operatorClaims(m, true) }, false, http.StatusOK, true},
		{"operator with platform.tenants.view is not narrowed", func(m string) *jwt.Claims { return operatorClaims(m, false, view) }, false, http.StatusOK, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			self := uuid.NewString()
			repo := &recordingLeadsRepo{}
			h := handleListLeads(silentLog(), newH8App(repo))

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequestWithContext(h8Ctx(t.Context(), tc.claims(self)), http.MethodGet, "/api/v1/crm/leads", nil))
			if rec.Code != http.StatusOK || repo.calls != 1 {
				t.Fatalf("plain list: %d %s (repo calls %d)", rec.Code, rec.Body.String(), repo.calls)
			}
			if gotSelf := slices.Equal(repo.last.SelfFilter, []string{self}); gotSelf != tc.wantSelf {
				t.Fatalf("SelfFilter forwarded = %v, narrowed=%v, want narrowed=%v", repo.last.SelfFilter, gotSelf, tc.wantSelf)
			}

			repo2 := &recordingLeadsRepo{}
			rec = httptest.NewRecorder()
			handleListLeads(silentLog(), newH8App(repo2)).ServeHTTP(rec,
				httptest.NewRequestWithContext(h8Ctx(t.Context(), tc.claims(self)), http.MethodGet, "/api/v1/crm/leads?assignee="+other, nil))
			if rec.Code != tc.probeOther || (repo2.calls == 1) != tc.probeOtherOK {
				t.Fatalf("?assignee=other: %d %s (repo calls %d), want %d reached=%v", rec.Code, rec.Body.String(), repo2.calls, tc.probeOther, tc.probeOtherOK)
			}
		})
	}
}
