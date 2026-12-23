package authn_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

func TestSatisfiesInTenant(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	member := authn.WithClaims(t.Context(), &tokenclaims.Claims{TenantID: tenantA, Permissions: []string{p.Tenants.View}})
	if !authn.SatisfiesInTenant(member, tenancy.ID(tenantA), p.Tenants.View) {
		t.Error("own tenant with the permission -> true")
	}
	if !authn.SatisfiesInTenant(member, tenancy.ID(strings.ToUpper(tenantA)), p.Tenants.View) {
		t.Error("uppercase spelling of own tenant -> true")
	}
	if authn.SatisfiesInTenant(member, tenancy.ID(tenantB), p.Tenants.View) {
		t.Error("another tenant -> false (D2)")
	}
	if authn.SatisfiesInTenant(member, tenancy.ID("not-a-uuid"), p.Tenants.View) {
		t.Error("unparseable tenant -> false")
	}
	op := authn.WithClaims(t.Context(), &tokenclaims.Claims{TenantID: tenantA, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, Permissions: []string{p.Platform.TenantsView}})
	if !authn.SatisfiesInTenant(op, tenancy.ID(tenantB), p.Tenants.View) {
		t.Error("operator with platform.tenants.view -> any tenant")
	}
	if authn.SatisfiesInTenant(t.Context(), tenantA, p.Tenants.View) {
		t.Error("no claims -> false")
	}
}

func TestDenySelfPerson(t *testing.T) {
	t.Parallel()
	const other = "0190a000-0000-7000-8000-0000000000bb"
	const self = "0190a000-0000-7000-8000-0000000000ff"
	mk := func(super bool) *tokenclaims.Claims {
		c := &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem, IsSuperUser: super, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true}
		c.Subject = self
		return c
	}
	for _, tc := range []struct {
		name   string
		claims *tokenclaims.Claims
		path   string
		want   int
	}{
		{"self upper-case denied", mk(false), strings.ToUpper(self), 403},
		{"self denied", mk(false), self, 403},
		{"other allowed", mk(false), other, 200},
		{"super user self allowed", mk(true), self, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &sentinel{}
			h := authn.RequireFreshStamp(&fakeVerifier{claims: withFreshness(tc.claims)}, alwaysFresh{})(authn.DenySelfPerson("personId")(s.handler()))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, userReqWithVar(t, "personId", tc.path))
			if rec.Code != tc.want {
				t.Fatalf("status %d want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == http.StatusForbidden && !strings.Contains(rec.Body.String(), `"self_modification_forbidden"`) {
				t.Fatalf("body %s", rec.Body.String())
			}
			if (tc.want == 200) != s.called {
				t.Fatalf("handler called = %v", s.called)
			}
		})
	}
}

func TestDenySelfPerson_NoClaims_401(t *testing.T) {
	t.Parallel()
	s := &sentinel{}
	rec := httptest.NewRecorder()
	authn.DenySelfPerson("personId")(s.handler()).ServeHTTP(rec, userReqWithVar(t, "personId", tenantA))
	if rec.Code != http.StatusUnauthorized || s.called {
		t.Fatalf("status %d called=%v", rec.Code, s.called)
	}
}
