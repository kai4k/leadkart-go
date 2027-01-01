package authn_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

const platformTenantID = "0190a000-0000-7000-8000-0000000000bb"

// A company caller's token names its own company, never the platform: the platform tenant's id comes
// from the resolver, and a platform-slug token falls back to its own tenant. A lookup that fails
// fails the request: unknown must not read as "every tenant is a company".
func TestPlatformTenant_ResolvedByTheAuthGate(t *testing.T) {
	t.Parallel()
	company := &tokenclaims.Claims{TenantID: tenantA, TenantSlug: "acme"}
	platform := &tokenclaims.Claims{TenantID: platformTenantID, TenantSlug: authn.PlatformTenantSlug}
	resolves := func(context.Context) (tenancy.ID, error) { return platformTenantID, nil }
	unknown := func(context.Context) (tenancy.ID, error) { return "", nil }
	broken := func(context.Context) (tenancy.ID, error) { return "", errors.New("connection refused") }

	for _, tc := range []struct {
		name    string
		resolve authn.PlatformTenantFunc // nil: no middleware
		claims  *tokenclaims.Claims
		status  int
		want    tenancy.ID
	}{
		{"company caller, resolver known", resolves, company, http.StatusOK, platformTenantID},
		{"company caller, no platform tenant yet", unknown, company, http.StatusOK, ""},
		{"company caller, no middleware", nil, company, http.StatusOK, ""},
		{"platform caller, no middleware", nil, platform, http.StatusOK, platformTenantID},
		{"platform caller, no platform tenant row", unknown, platform, http.StatusOK, platformTenantID},
		{"company caller, lookup fails", broken, company, http.StatusServiceUnavailable, ""},
		{"platform caller, lookup fails", broken, platform, http.StatusServiceUnavailable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			claims := freshClaims(stampFresh)
			claims.TenantID, claims.TenantSlug = tc.claims.TenantID, tc.claims.TenantSlug
			var got tenancy.ID
			probe := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				facts, _ := authn.FactsFrom(r.Context())
				got = facts.PlatformTenantID
			})
			h := authn.RequireFreshStamp(&fakeVerifier{claims: claims}, &fakeStampValidator{fresh: true})(probe)
			if tc.resolve != nil {
				h = authn.PlatformTenant(tc.resolve)(h)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			req.Header.Set("Authorization", "Bearer x")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.status || got != tc.want {
				t.Fatalf("status %d platform id %q, want %d %q", rec.Code, got, tc.status, tc.want)
			}
		})
	}
}
