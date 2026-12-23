package ports

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/imports/app"
	"github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog/importlogtest"
	"github.com/stretchr/testify/require"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

var (
	httpNow     = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	httpTenant  = "0190a000-0000-7000-8000-00000000000a"
	httpActor   = memberid.ID("0190a000-0000-7000-8000-0000000000aa")
	silentLogFn = func() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
)

// seeded is a fake log holding one users import and one leads import of the tenant, and one users
// import of another company.
func seeded(t *testing.T) (*importlogtest.FakeRepository, importlog.ID, importlog.ID, importlog.ID) {
	t.Helper()
	repo := importlogtest.NewFakeRepository()
	mk := func(tid string, kind string, started time.Time) importlog.ID {
		id := importlog.ID(uuid.NewString())
		repo.Seed(importlog.UnmarshalFromDB(tenancy.ID(tid), id, kind, kind+".xlsx", importlog.Actor{MembershipID: httpActor},
			started, started, 10, 0, importlog.StatusDone))
		return id
	}
	users := mk(httpTenant, "users", httpNow.Add(-time.Hour))
	leads := mk(httpTenant, "opening_bills", httpNow.Add(-2*time.Hour))
	other := mk(uuid.NewString(), "users", httpNow.Add(-3*time.Hour))
	return repo, users, leads, other
}

func appOver(repo *importlogtest.FakeRepository) app.Application {
	clock := func() time.Time { return httpNow }
	return app.Application{Queries: app.Queries{
		ListImports: query.NewListImportsHandler(repo, clock),
		GetImport:   query.NewGetImportHandler(repo, clock),
	}}
}

// memberClaims is a member of the tenant; mayImport makes them a super user of the company (who holds
// identity.users.import), otherwise they hold no permission.
func memberClaims(mayImport bool) *jwt.Claims {
	c := &jwt.Claims{TenantID: httpTenant, TenantSlug: "acme", MembershipID: httpActor.String(), IsSuperUser: mayImport}
	c.Subject = "0190a000-0000-7000-8000-0000000000ff"
	return c
}

func serve(t *testing.T, h http.Handler, c *jwt.Claims, target string, pathID string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(c.TenantID))
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if pathID != "" {
		r.SetPathValue("importId", pathID)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func wantProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status || !strings.Contains(rec.Body.String(), `"`+code+`"`) {
		t.Fatalf("answer = %d %s, want %d %s", rec.Code, rec.Body.String(), status, code)
	}
}

func TestImportsHTTP_KindGate(t *testing.T) {
	t.Parallel()
	repo, _, _, _ := seeded(t)
	h := handleListImports(silentLogFn(), appOver(repo))

	for _, tc := range []struct {
		name, target string
		importer     bool
		status       int
		code         string
	}{
		{"no kind", "/api/v1/imports", true, http.StatusBadRequest, ErrCodeInvalidFilter},
		{"not a kind", "/api/v1/imports?kind=staff", true, http.StatusBadRequest, ErrCodeInvalidFilter},
		{"a kind the caller may not import", "/api/v1/imports?kind=users", false, http.StatusForbidden, ErrCodeForbidden},
		{"a bad cursor", "/api/v1/imports?kind=users&cursor=nope", true, http.StatusBadRequest, ErrCodeInvalidCursor},
		{"a bad page size", "/api/v1/imports?kind=users&page_size=0", true, http.StatusBadRequest, "invalid_page_size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := serve(t, h, memberClaims(tc.importer), tc.target, "")
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("answer = %d %s, want %d %s", rec.Code, rec.Body.String(), tc.status, tc.code)
			}
		})
	}
}

func TestImportsHTTP_ListsTheCompanysImportsOfTheKind(t *testing.T) {
	t.Parallel()
	repo, users, _, _ := seeded(t)
	rec := serve(t, handleListImports(silentLogFn(), appOver(repo)), memberClaims(true), "/api/v1/imports?kind=users", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body.String())
	}
	var got ListImportsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Imports) != 1 || got.Imports[0].ID != users.String() || got.HasMore || got.NextCursor != "" {
		t.Fatalf("imports = %+v, want only the company's users import", got)
	}
	e := got.Imports[0]
	if e.Kind != "users" || e.FileName != "users.xlsx" || e.ActorMembershipID != httpActor.String() || e.OperatorPersonID != "" ||
		e.CreatedCount != 10 || e.FailedCount != 0 || e.Status != "done" || !e.StartedAt.Equal(httpNow.Add(-time.Hour)) {
		t.Fatalf("entry = %+v", e)
	}
	if strings.Contains(rec.Body.String(), "operator_person_id") {
		t.Fatalf("a member's import names no operator: %s", rec.Body.String())
	}
}

func TestImportsHTTP_GetImport(t *testing.T) {
	t.Parallel()
	repo, users, leads, other := seeded(t)
	h := handleGetImport(silentLogFn(), appOver(repo))

	rec := serve(t, h, memberClaims(true), "/api/v1/imports/"+users.String(), strings.ToUpper(users.String()))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"`+users.String()+`"`) {
		t.Fatalf("own users import: %d %s", rec.Code, rec.Body.String())
	}
	// another company's import, a kind the caller may not read (no permission is mapped for leads yet),
	// and an unknown id all read the same: not found
	for _, id := range []importlog.ID{other, leads, importlog.ID(uuid.NewString())} {
		wantProblem(t, serve(t, h, memberClaims(true), "/api/v1/imports/x", id.String()), http.StatusNotFound, ErrCodeImportNotFound)
	}
	// a caller without identity.users.import does not learn that a users import exists
	wantProblem(t, serve(t, h, memberClaims(false), "/api/v1/imports/x", users.String()), http.StatusNotFound, ErrCodeImportNotFound)
	wantProblem(t, serve(t, h, memberClaims(true), "/api/v1/imports/x", "nope"), http.StatusBadRequest, ErrCodeInvalidImportID)
}

// LeadKart staff who ran an import are "by support" to the company; only a platform operator learns
// which staff person it was (ADR 0076).
func TestImportsHTTP_StaffAreBySupportToTheCompany(t *testing.T) {
	t.Parallel()
	repo := importlogtest.NewFakeRepository()
	staffPerson := importlog.PersonID(uuid.NewString())
	id := importlog.ID(uuid.NewString())
	repo.Seed(importlog.UnmarshalFromDB(tenancy.ID(httpTenant), id, "users", "team.csv", importlog.Actor{OperatorPersonID: staffPerson},
		httpNow, httpNow, 3, 0, importlog.StatusDone))
	h := handleGetImport(silentLogFn(), appOver(repo))

	member := serve(t, h, memberClaims(true), "/api/v1/imports/x", id.String())
	var got ImportLogEntryDto
	if err := json.Unmarshal(member.Body.Bytes(), &got); err != nil || member.Code != http.StatusOK {
		t.Fatalf("member read: %d %s", member.Code, member.Body.String())
	}
	if !got.BySupport || got.OperatorPersonID != "" || got.ActorMembershipID != "" || strings.Contains(member.Body.String(), staffPerson.String()) {
		t.Fatalf("the company read %s; want by_support and no staff person", member.Body.String())
	}

	op := &jwt.Claims{TenantID: uuid.NewString(), TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, IsSuperUser: true,
		MembershipID: uuid.NewString()}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), op), tenancy.ID(httpTenant))
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/imports/x", http.NoBody)
	r.SetPathValue("importId", id.String())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("operator read: %d %s", rec.Code, rec.Body.String())
	}
	if !got.BySupport || got.OperatorPersonID != staffPerson.String() {
		t.Fatalf("the operator read %s; want the staff person", rec.Body.String())
	}
}

// The list pages newest first by (started_at, id) with an opaque cursor.
func TestImportsHTTP_ListPagesNewestFirst(t *testing.T) {
	t.Parallel()
	repo := importlogtest.NewFakeRepository()
	var ids []importlog.ID
	for i := range 3 {
		id := importlog.ID(uuid.NewString())
		at := httpNow.Add(-time.Hour - time.Duration(i)*time.Minute)
		repo.Seed(importlog.UnmarshalFromDB(tenancy.ID(httpTenant), id, "users", "f.csv", importlog.Actor{MembershipID: httpActor}, at, at, 1, 0, importlog.StatusRunning))
		ids = append(ids, id)
	}
	h := handleListImports(silentLogFn(), appOver(repo))
	page := func(target string) ListImportsResponse {
		rec := serve(t, h, memberClaims(true), target, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", target, rec.Code, rec.Body.String())
		}
		var out ListImportsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}
	first := page("/api/v1/imports?kind=users&page_size=2")
	if len(first.Imports) != 2 || first.Imports[0].ID != ids[0].String() || first.Imports[1].ID != ids[1].String() || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("first page = %+v", first)
	}
	if _, err := pagination.Decode(first.NextCursor, pagination.BindTenant(pagination.ListImportsImports, httpTenant)); err != nil {
		t.Fatalf("cursor: %v", err)
	}
	second := page("/api/v1/imports?kind=users&page_size=2&cursor=" + first.NextCursor)
	if len(second.Imports) != 1 || second.Imports[0].ID != ids[2].String() || second.HasMore {
		t.Fatalf("second page = %+v", second)
	}
	// a running import idle past StaleAfter reads stopped
	if first.Imports[0].Status != "stopped" {
		t.Fatalf("an import idle since %v read %q at %v", first.Imports[0].UpdatedAt, first.Imports[0].Status, httpNow)
	}
}

// The workbook kinds (ADR 0081) are read by whoever may import them (admin tier): suppliers by
// purchase.suppliers.import, products and batches by inventory.catalog.import, customer accounts and
// opening bills by orders.customers.import. One import permission never reads another's kinds.
func TestImportsHTTP_WorkbookKindsReadByTheirImportPermission(t *testing.T) {
	t.Parallel()
	repo := importlogtest.NewFakeRepository()
	h := handleListImports(silentLogFn(), appOver(repo))
	admin, clerk := 10, 40
	holderAt := func(rank int, perm string) *jwt.Claims {
		c := memberClaims(false)
		c.Permissions, c.Rank = []string{perm}, &rank
		return c
	}
	holder := func(perm string) *jwt.Claims { return holderAt(admin, perm) }
	p := permission.IdentityPermissions
	for kind, perm := range map[string]string{
		"suppliers": p.Purchase.Suppliers.Import, "products": p.Inventory.Catalog.Import, "batches": p.Inventory.Catalog.Import,
		"customer_accounts": p.Orders.Customers.Import, "opening_receivables": p.Orders.Customers.Import,
	} {
		if rec := serve(t, h, holder(perm), "/api/v1/imports?kind="+kind, ""); rec.Code != http.StatusOK {
			t.Fatalf("%s with %s: %d %s", kind, perm, rec.Code, rec.Body.String())
		}
		wantProblem(t, serve(t, h, holder(p.Users.Import), "/api/v1/imports?kind="+kind, ""), http.StatusForbidden, ErrCodeForbidden)
	}
	wantProblem(t, serve(t, h, holder(p.Inventory.Catalog.Import), "/api/v1/imports?kind=suppliers", ""), http.StatusForbidden, ErrCodeForbidden)
	// the import permissions are admin tier only: a stale grant below the tier reads nothing
	wantProblem(t, serve(t, h, holderAt(clerk, p.Purchase.Suppliers.Import), "/api/v1/imports?kind=suppliers", ""), http.StatusForbidden, ErrCodeForbidden)
}

// LF-SB-2: every list binds its cursors to its key and the caller's tenant, so one of another tenant or another list is 400 invalid_cursor.
func TestImportsHTTP_ListRefusesACursorOfAnotherTenantOrList(t *testing.T) {
	t.Parallel()
	repo := importlogtest.NewFakeRepository()
	for i := range 2 { // two imports: a page of one has a next page
		at := httpNow.Add(-time.Duration(i+1) * time.Hour)
		repo.Seed(importlog.UnmarshalFromDB(tenancy.ID(httpTenant), importlog.ID(uuid.NewString()), "users", "users.xlsx", importlog.Actor{MembershipID: httpActor}, at, at, 1, 0, importlog.StatusDone))
	}
	h := handleListImports(silentLogFn(), appOver(repo))
	get := func(cursor string) *httptest.ResponseRecorder {
		return serve(t, h, memberClaims(true), "/api/v1/imports?kind=users&page_size=1&cursor="+url.QueryEscape(cursor), "")
	}
	bindtest.ForTenant(t, pagination.ListImportsImports, httpTenant,
		func(t *testing.T) string { return bindtest.NextCursor(t, get("")) },
		func(t *testing.T, b pagination.Binding) string {
			token, err := pagination.Encode(pagination.Cursor{SortValue: time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC), ID: uuid.NewString()}, b)
			require.NoError(t, err)
			return token
		},
		get)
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
		{"importId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parseImportID(w, r)
			return string(id), ok
		}, "importId"},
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
