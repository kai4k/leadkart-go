package authn_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// fakeVerifier is a minimal authn.Verifier so tests avoid minting real
// HMAC-signed tokens (production wires *jwt.Issuer).
type fakeVerifier struct {
	wantToken string
	claims    *tokenclaims.Claims
	err       error
}

func (f *fakeVerifier) Verify(token string) (*tokenclaims.Claims, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.wantToken != "" && token != f.wantToken {
		return nil, errors.New("fake: unexpected token")
	}
	return f.claims, nil
}

// alwaysFresh reports every stamp fresh — for the authz-branch tests here;
// freshness itself is covered in security_stamp_test.go.
type alwaysFresh struct{}

func (alwaysFresh) IsFresh(_ context.Context, _, _, _ string) (bool, bool, error) {
	return true, true, nil
}

// IsSessionLive: these tests are about routing and authorization of an
// impersonation token, not its liveness (see security_stamp_test.go).
func (alwaysFresh) IsSessionLive(_ context.Context, _, _ string, _ tenancy.ID) (bool, error) {
	return true, nil
}

// withFreshness fills Subject + SecurityStamp + FamilyID (the session) so
// RequireFreshStamp's empty-claim guards don't fire, letting non-freshness branch
// tests reach their assertion.
func withFreshness(c *tokenclaims.Claims) *tokenclaims.Claims {
	if c.Subject == "" {
		c.Subject = "01999999-aaaa-7000-8000-aaaaaaaaaaaa"
	}
	if c.SecurityStamp == "" {
		c.SecurityStamp = "00000000-0000-7000-8000-000000000001"
	}
	if c.FamilyID == "" {
		c.FamilyID = "00000000-0000-7000-8000-0000000000f1"
	}
	if c.Act != nil { // a real session token names its session and its operator (the subject)
		if c.Act.SessionID == "" {
			c.Act.SessionID = "0190a000-0000-7000-8000-0000000000a1"
		}
		c.Act.Sub = c.Subject
	}
	return c
}

// sentinel is the protected handler: records that it ran plus the claims and
// tenant ID bound to ctx, so tests can assert what the middleware propagated.
type sentinel struct {
	called   bool
	claims   *tokenclaims.Claims
	tenantID tenancy.ID
}

func (s *sentinel) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.called = true
		s.claims, _ = authn.ClaimsFromContext(r.Context())
		s.tenantID, _ = tenancy.FromContext(r.Context())
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
}

func newRequest(t *testing.T, authHeader string) *http.Request {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	return req
}

func TestRequireAuth_MissingHeader_Returns401(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{claims: &tokenclaims.Claims{TenantID: tenantA}}
	s := &sentinel{}
	mw := authn.RequireAuth(v)(s.handler())

	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, ""))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401", rec.Code)
	}
	if s.called {
		t.Fatal("next handler ran despite missing bearer")
	}
	if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
		t.Fatalf("WWW-Authenticate: got %q want Bearer challenge", got)
	}
}

func TestRequireAuth_MalformedBearer_Returns401(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, header string
	}{
		{"raw token (no scheme)", "abcdef"},
		{"wrong scheme", "Basic dXNlcjpwYXNz"},
		{"empty token after scheme", "Bearer "},
		{"Bearer-only", "Bearer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := &fakeVerifier{}
			s := &sentinel{}
			mw := authn.RequireAuth(v)(s.handler())
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, newRequest(t, tc.header))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s: got %d want 401", tc.name, rec.Code)
			}
			if s.called {
				t.Fatalf("%s: next ran", tc.name)
			}
		})
	}
}

func TestRequireAuth_VerifierFails_Returns401(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{err: errBadToken}
	s := &sentinel{}
	mw := authn.RequireAuth(v)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer fake.token.here"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401", rec.Code)
	}
	if s.called {
		t.Fatal("next ran despite verify failure")
	}
}

func TestRequireAuth_ValidToken_PopulatesClaimsAndCallsNext(t *testing.T) {
	t.Parallel()
	want := &tokenclaims.Claims{
		TenantID:    "tenant-1",
		IsSuperUser: false,
		Permissions: []string{permission.IdentityPermissions.Roles.View},
	}
	v := &fakeVerifier{wantToken: "good.token", claims: want}
	s := &sentinel{}
	mw := authn.RequireAuth(v)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer good.token"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rec.Code)
	}
	if !s.called {
		t.Fatal("next did not run")
	}
	if s.claims != want {
		t.Fatalf("claims on ctx: got %+v want %+v", s.claims, want)
	}
}

func TestRequireAuth_BindsTenantContextFromClaim(t *testing.T) {
	// multi-tenancy.md: RequireAuth bridges the tenant_id claim into ctx so
	// downstream repos under TxScopeTenant can resolve the app.tenant_id GUC.
	t.Parallel()
	const wantTenant = "019dfe62-d263-7a20-b7de-08df2621c8eb"
	v := &fakeVerifier{
		wantToken: "tok",
		claims:    &tokenclaims.Claims{TenantID: wantTenant},
	}
	s := &sentinel{}
	mw := authn.RequireAuth(v)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rec.Code)
	}
	if !s.called {
		t.Fatal("next did not run")
	}
	if string(s.tenantID) != wantTenant {
		t.Fatalf("tenant ctx: got %q want %q", s.tenantID, wantTenant)
	}
}

func TestRequireAuth_EmptyTenantIDClaim_Returns401(t *testing.T) {
	// Empty tenant_id is an issuance bug; fail closed rather than let it fail
	// opaquely at the repo layer when TxScopeTenant sets the GUC.
	t.Parallel()
	cases := []struct {
		name     string
		tenantID string
	}{
		{"empty", ""},
		{"whitespace only", "   "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := &fakeVerifier{
				wantToken: "tok",
				claims:    &tokenclaims.Claims{TenantID: tc.tenantID},
			}
			s := &sentinel{}
			mw := authn.RequireAuth(v)(s.handler())
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status: got %d want 401", rec.Code)
			}
			if s.called {
				t.Fatal("next ran despite missing tenant_id claim")
			}
		})
	}
}

func TestRequireAuth_AcceptsCaseInsensitiveScheme(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{wantToken: "tok", claims: &tokenclaims.Claims{TenantID: tenantA}}
	s := &sentinel{}
	mw := authn.RequireAuth(v)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "bearer tok"))
	if rec.Code != http.StatusOK {
		t.Fatalf("lowercase bearer: got %d want 200", rec.Code)
	}
	if !s.called {
		t.Fatal("next did not run on lowercase bearer scheme")
	}
}

// ----- RequirePermission ---------------------------------------------------

func TestRequirePermission_NoBearer_Returns401(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{}
	s := &sentinel{}
	mw := authn.RequirePermission(v, alwaysFresh{}, permission.IdentityPermissions.Roles.View)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401", rec.Code)
	}
}

func TestRequirePermission_ClaimsLackPermission_Returns403(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{
		wantToken: "tok",
		claims: withFreshness(&tokenclaims.Claims{
			TenantID:    tenantA,
			Permissions: []string{permission.IdentityPermissions.Users.View}, // not Roles.View
		}),
	}
	s := &sentinel{}
	mw := authn.RequirePermission(v, alwaysFresh{}, permission.IdentityPermissions.Roles.View)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status: got %d want 403", rec.Code)
	}
	if s.called {
		t.Fatal("next ran despite missing permission")
	}
	// The BFF reads 401 + WWW-Authenticate as "refresh silently": a 403 must not carry it.
	if got := rec.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("WWW-Authenticate on a 403 = %q, want none", got)
	}
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), "forbidden") {
		t.Fatalf("body: got %q want forbidden code", string(body))
	}
}

func TestRequirePermission_PermissionPresent_Returns200(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{
		wantToken: "tok",
		claims: withFreshness(&tokenclaims.Claims{
			TenantID: tenantA,
			Permissions: []string{
				permission.IdentityPermissions.Roles.View,
				permission.IdentityPermissions.Users.View,
			},
		}),
	}
	s := &sentinel{}
	mw := authn.RequirePermission(v, alwaysFresh{}, permission.IdentityPermissions.Roles.View)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rec.Code)
	}
	if !s.called {
		t.Fatal("next did not run")
	}
}

func TestRequirePermission_SuperUser_BypassesCheck(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{
		wantToken: "tok",
		claims: withFreshness(&tokenclaims.Claims{
			TenantID:    tenantA,
			IsSuperUser: true,
			// nil perms: SuperUser short-circuits the check.
			Permissions: nil,
		}),
	}
	s := &sentinel{}
	mw := authn.RequirePermission(v, alwaysFresh{},
		permission.IdentityPermissions.Tenants.Suspend)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	if rec.Code != http.StatusOK {
		t.Fatalf("SuperUser bypass: got %d want 200", rec.Code)
	}
	if !s.called {
		t.Fatal("SuperUser bypass: next did not run")
	}
}

func TestRequirePermission_PanicsOnUnknownPermissionName(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{}
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic on unknown permission name (wiring bug)")
		}
	}()
	_ = authn.RequirePermission(v, alwaysFresh{}, "made.up.permission.x") // arch-test:ignore-err - test fixture setup
}

func TestRequireAuth_PanicsOnNilVerifier(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic on nil verifier")
		}
	}()
	_ = authn.RequireAuth(nil) // arch-test:ignore-err - test fixture setup
}

// ----- RequireAnyPermission ------------------------------------------------

func TestRequireAnyPermission_OneOfManyPresent_Returns200(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{
		wantToken: "tok",
		claims: withFreshness(&tokenclaims.Claims{
			TenantID:    tenantA,
			Permissions: []string{permission.IdentityPermissions.Roles.View},
		}),
	}
	s := &sentinel{}
	mw := authn.RequireAnyPermission(v, alwaysFresh{},
		permission.IdentityPermissions.Roles.View,
		permission.IdentityPermissions.Roles.Update,
	)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rec.Code)
	}
}

func TestRequireAnyPermission_NonePresent_Returns403(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{
		wantToken: "tok",
		claims: withFreshness(&tokenclaims.Claims{
			TenantID:    tenantA,
			Permissions: []string{permission.IdentityPermissions.Users.View},
		}),
	}
	s := &sentinel{}
	mw := authn.RequireAnyPermission(v, alwaysFresh{},
		permission.IdentityPermissions.Roles.View,
		permission.IdentityPermissions.Roles.Update,
	)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status: got %d want 403", rec.Code)
	}
}

func TestRequireAnyPermission_SuperUser_Bypass(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{
		wantToken: "tok",
		claims:    withFreshness(&tokenclaims.Claims{TenantID: tenantA, IsSuperUser: true}),
	}
	s := &sentinel{}
	mw := authn.RequireAnyPermission(v, alwaysFresh{},
		permission.IdentityPermissions.Roles.Assign,
	)(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	if rec.Code != http.StatusOK {
		t.Fatalf("super-user bypass: got %d want 200", rec.Code)
	}
}

func TestRequireAnyPermission_PanicsOnEmptyList(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{}
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic on empty permission list")
		}
	}()
	_ = authn.RequireAnyPermission(v, alwaysFresh{}) // arch-test:ignore-err - test fixture setup
}

// ----- RequirePlatform -----------------------------------------------------

func TestRequirePlatform_TokenIsPlatform_Returns200(t *testing.T) {
	t.Parallel()
	// Slug anchor + IsPlatform flag together (migration 20260507000008).
	v := &fakeVerifier{
		wantToken: "tok",
		claims: withFreshness(&tokenclaims.Claims{
			TenantID:   tenantA,
			TenantSlug: authn.PlatformTenantSlug,
			IsPlatform: true,
		}),
	}
	s := &sentinel{}
	mw := authn.RequirePlatform(v, alwaysFresh{})(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rec.Code)
	}
}

func TestRequirePlatform_IsPlatformWithoutSlug_Returns403(t *testing.T) {
	// is_platform=true but tenant_slug != platform: the slug anchor rejects it.
	t.Parallel()
	v := &fakeVerifier{
		wantToken: "tok",
		claims: withFreshness(&tokenclaims.Claims{
			TenantID:   tenantA,
			TenantSlug: "some-other-slug",
			IsPlatform: true,
		}),
	}
	s := &sentinel{}
	mw := authn.RequirePlatform(v, alwaysFresh{})(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status: got %d want 403 (slug anchor must reject IsPlatform without matching slug)", rec.Code)
	}
}

func TestRequirePlatform_TenantToken_Returns403(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{
		wantToken: "tok",
		claims:    withFreshness(&tokenclaims.Claims{TenantID: tenantA, IsPlatform: false}),
	}
	s := &sentinel{}
	mw := authn.RequirePlatform(v, alwaysFresh{})(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, "Bearer tok"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status: got %d want 403", rec.Code)
	}
	if s.called {
		t.Fatal("next ran for non-platform token")
	}
}

func TestRequirePlatform_NoBearer_Returns401(t *testing.T) {
	t.Parallel()
	v := &fakeVerifier{}
	s := &sentinel{}
	mw := authn.RequirePlatform(v, alwaysFresh{})(s.handler())
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, newRequest(t, ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401", rec.Code)
	}
}

func (alwaysFresh) EndSession(context.Context, string, string) {}

// errBadToken stands in for the issuer's invalid-token error; the middleware treats any verify error alike.
var errBadToken = errors.New("invalid token")
