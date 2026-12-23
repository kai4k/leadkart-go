package authn_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

const platformTenantID = "0190a000-0000-7000-8000-0000000000bb"

// A company caller's token names its own company, never the platform: the platform tenant's id
// comes from the resolver the middleware installs, and a platform-slug token falls back to its own tenant.
func TestPlatformTenantMiddleware_DistinguishesThePlatformFromACompany(t *testing.T) {
	t.Parallel()
	company := &tokenclaims.Claims{TenantID: tenantA, TenantSlug: "acme", MembershipID: selfMem}
	platform := &tokenclaims.Claims{TenantID: platformTenantID, TenantSlug: authn.PlatformTenantSlug, MembershipID: selfMem}
	resolves := func(context.Context) tenancy.ID { return platformTenantID }
	unknown := func(context.Context) tenancy.ID { return "" }

	for _, tc := range []struct {
		name    string
		resolve authn.PlatformTenantFunc // nil: no middleware
		claims  *tokenclaims.Claims
		want    tenancy.ID
	}{
		{"company caller, resolver known", resolves, company, platformTenantID},
		{"company caller, resolver unknown", unknown, company, ""},
		{"company caller, no middleware", nil, company, ""},
		{"platform caller, no middleware", nil, platform, platformTenantID},
		{"platform caller, resolver unknown", unknown, platform, platformTenantID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got tenancy.ID
			probe := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				facts, _ := authn.FactsFrom(authn.WithClaims(r.Context(), tc.claims))
				got = facts.PlatformTenantID
			})
			h := http.Handler(probe)
			if tc.resolve != nil {
				h = authn.PlatformTenant(tc.resolve)(probe)
			}
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
			if got != tc.want {
				t.Fatalf("PlatformTenantID = %q, want %q", got, tc.want)
			}
		})
	}
}
