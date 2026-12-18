// http_listleads_h8_test.go — focused white-box test for reviewer H8:
// when SelfFilter is active (caller LACKS crm.leads.read_all), a
// caller-supplied ?assignee=<other> MUST 403. Same-membership /
// absent assignee MUST flow through to the repository (200).

package ports

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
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
	sort  listquery.Sort
	err   error // what ListSorted answers, when set
	page  pagination.Page[crmlead.Listed]
}

func (r *recordingLeadsRepo) Add(context.Context, *crmlead.CrmLead) error { panic("unused") }
func (r *recordingLeadsRepo) AddMany(context.Context, tenant.ID, []*crmlead.CrmLead) error {
	panic("unused")
}
func (r *recordingLeadsRepo) ListIDsBySourceKeys(context.Context, tenant.ID, bulkimport.Kind, []string) (map[string]crmlead.Keyed, error) {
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
func (r *recordingLeadsRepo) ListPage(context.Context, tenant.ID, crmlead.ListFilter, pagination.Cursor, int) (pagination.Page[*crmlead.CrmLead], error) {
	panic("unused")
}
func (r *recordingLeadsRepo) GetListed(context.Context, tenant.ID, crmlead.ID) (crmlead.Listed, error) {
	panic("unused")
}
func (r *recordingLeadsRepo) ListSorted(_ context.Context, _ tenant.ID, f crmlead.ListFilter, s listquery.Sort, _ pagination.Cursor, _ int) (pagination.Page[crmlead.Listed], error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.last, r.sort = f, s
	return r.page, r.err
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

func (fixedBusinessDay) OffsetMinutes(context.Context, tenant.ID) (int, error) { return 330, nil }

func TestMain(m *testing.M) {
	// the list handlers parse through their sealed specs, as cmd/api seals them at startup
	for _, s := range ListSpecs() {
		if err := listquery.Seal(s); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}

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
