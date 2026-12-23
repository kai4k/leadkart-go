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

// The middleware installs the resolver on the request context for the handlers behind it.
func TestPlatformTenantMiddleware_InstallsTheResolver(t *testing.T) {
	t.Parallel()
	var got tenancy.ID
	h := authn.PlatformTenant(func(context.Context) tenancy.ID { return platformTenantID })(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		c := &tokenclaims.Claims{TenantID: tenantA, TenantSlug: "acme", MembershipID: selfMem}
		facts, _ := authn.FactsFrom(authn.WithClaims(r.Context(), c))
		got = facts.PlatformTenantID
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if got != platformTenantID {
		t.Fatalf("platform id behind the middleware = %q, want %q", got, platformTenantID)
	}
}

const platformTenantID = "0190a000-0000-7000-8000-0000000000bb"
