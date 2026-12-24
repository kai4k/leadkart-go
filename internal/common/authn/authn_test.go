package authn_test

import (
	"context"
	"errors"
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

func TestRequireAuth_Refuses401(t *testing.T) {
	t.Parallel()
	ok := &fakeVerifier{claims: &tokenclaims.Claims{TenantID: tenantA}}
	cases := []struct {
		name, header string
		verifier     *fakeVerifier
	}{
		{"missing header", "", ok},
		{"raw token (no scheme)", "abcdef", ok},
		{"wrong scheme", "Basic dXNlcjpwYXNz", ok},
		{"empty token after scheme", "Bearer ", ok},
		{"Bearer-only", "Bearer", ok},
		{"verify fails", "Bearer fake.token.here", &fakeVerifier{err: errBadToken}},
		// an empty tenant_id is an issuance bug: fail closed, not at the repository GUC
		{"empty tenant_id", "Bearer tok", &fakeVerifier{claims: &tokenclaims.Claims{}}},
		{"whitespace tenant_id", "Bearer tok", &fakeVerifier{claims: &tokenclaims.Claims{TenantID: "   "}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &sentinel{}
			rec := httptest.NewRecorder()
			authn.RequireAuth(tc.verifier)(s.handler()).ServeHTTP(rec, newRequest(t, tc.header))
			if rec.Code != http.StatusUnauthorized || s.called {
				t.Fatalf("status = %d, next ran = %v, want 401 and not run", rec.Code, s.called)
			}
			if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
				t.Fatalf("WWW-Authenticate: got %q want Bearer challenge", got)
			}
		})
	}
}

// RequireAuth bridges the tenant_id claim into ctx so downstream repos under TxScopeTenant can
// resolve the app.tenant_id GUC.
func TestRequireAuth_ValidToken_BindsClaimsAndTenant(t *testing.T) {
	t.Parallel()
	const wantTenant = "019dfe62-d263-7a20-b7de-08df2621c8eb"
	want := &tokenclaims.Claims{TenantID: wantTenant, Permissions: []string{permission.IdentityPermissions.Roles.View}}
	for _, header := range []string{"Bearer good.token", "bearer good.token"} {
		s := &sentinel{}
		rec := httptest.NewRecorder()
		authn.RequireAuth(&fakeVerifier{wantToken: "good.token", claims: want})(s.handler()).ServeHTTP(rec, newRequest(t, header))
		if rec.Code != http.StatusOK || !s.called {
			t.Fatalf("%s: status = %d, next ran = %v", header, rec.Code, s.called)
		}
		if s.claims != want || string(s.tenantID) != wantTenant {
			t.Fatalf("%s: claims on ctx = %+v, tenant = %q", header, s.claims, s.tenantID)
		}
	}
}

func TestPermissionGates(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	gate := func(v authn.Verifier) func(http.Handler) http.Handler {
		return authn.RequirePermission(v, alwaysFresh{}, p.Roles.View)
	}
	anyOf := func(v authn.Verifier) func(http.Handler) http.Handler {
		return authn.RequireAnyPermission(v, alwaysFresh{}, p.Roles.View, p.Roles.Update)
	}
	platform := func(v authn.Verifier) func(http.Handler) http.Handler {
		return authn.RequirePlatform(v, alwaysFresh{})
	}
	holding := func(perms ...string) *tokenclaims.Claims {
		return &tokenclaims.Claims{TenantID: tenantA, Permissions: perms}
	}
	super := &tokenclaims.Claims{TenantID: tenantA, IsSuperUser: true}
	cases := []struct {
		name   string
		gate   func(authn.Verifier) func(http.Handler) http.Handler
		claims *tokenclaims.Claims // nil: no bearer
		want   int
	}{
		{"permission: no bearer", gate, nil, http.StatusUnauthorized},
		{"permission: lacked", gate, holding(p.Users.View), http.StatusForbidden},
		{"permission: held", gate, holding(p.Roles.View, p.Users.View), http.StatusOK},
		{"permission: super user", gate, super, http.StatusOK},
		{"any: one of many", anyOf, holding(p.Roles.View), http.StatusOK},
		{"any: none", anyOf, holding(p.Users.View), http.StatusForbidden},
		{"any: super user", anyOf, super, http.StatusOK},
		{"platform: no bearer", platform, nil, http.StatusUnauthorized},
		{"platform: platform token", platform, &tokenclaims.Claims{TenantID: tenantA, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true}, http.StatusOK},
		// the slug anchor rejects is_platform on any other tenant (migration 20260507000008)
		{"platform: flag without slug", platform, &tokenclaims.Claims{TenantID: tenantA, TenantSlug: "some-other-slug", IsPlatform: true}, http.StatusForbidden},
		{"platform: tenant token", platform, holding(), http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, header := &fakeVerifier{}, ""
			if tc.claims != nil {
				c := *tc.claims // super is shared between cases
				v.claims, header = withFreshness(&c), "Bearer tok"
			}
			s := &sentinel{}
			rec := httptest.NewRecorder()
			tc.gate(v)(s.handler()).ServeHTTP(rec, newRequest(t, header))
			if rec.Code != tc.want || s.called != (tc.want == http.StatusOK) {
				t.Fatalf("status = %d, next ran = %v, want %d", rec.Code, s.called, tc.want)
			}
			// The BFF reads 401 + WWW-Authenticate as "refresh silently": a 403 must not carry it.
			if tc.want == http.StatusForbidden {
				if got := rec.Header().Get("WWW-Authenticate"); got != "" || !strings.Contains(rec.Body.String(), "forbidden") {
					t.Fatalf("403 challenge = %q, body = %s", got, rec.Body.String())
				}
			}
		})
	}
}

// Wiring bugs stop the boot.
func TestGates_PanicOnBadWiring(t *testing.T) {
	t.Parallel()
	for name, wire := range map[string]func(){
		"nil verifier":            func() { authn.RequireAuth(nil) },
		"unknown permission name": func() { authn.RequirePermission(&fakeVerifier{}, alwaysFresh{}, "made.up.permission.x") },
		"empty permission list":   func() { authn.RequireAnyPermission(&fakeVerifier{}, alwaysFresh{}) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if r := recover(); r == nil {
					t.Fatal("expected panic")
				}
			}()
			wire()
		})
	}
}

func (alwaysFresh) EndSession(context.Context, string, string) {}

// errBadToken stands in for the issuer's invalid-token error; the middleware treats any verify error alike.
var errBadToken = errors.New("invalid token")
