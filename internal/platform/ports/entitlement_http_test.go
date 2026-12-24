package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
)

// A company's own token never reaches the staff's entitlement routes, whatever permissions it names.
func TestEntitlements_RefuseATenantToken(t *testing.T) {
	t.Parallel()
	claims := tenantClaims([]string{permission.IdentityPermissions.PlatformLeadEntitlements.Manage})
	a, _, _ := browseApp(t)
	for _, path := range []string{"/api/v1/platform/lead-entitlements", "/api/v1/platform/lead-entitlements/" + claims.TenantID} {
		if rec := doRequest(t, wireMux(t, claims, a), "GET", path, nil); rec.Code != http.StatusForbidden {
			t.Errorf("GET %s: %d %s, want 403", path, rec.Code, rec.Body.String())
		}
	}
}
