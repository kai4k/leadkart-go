//go:build integration

// arch-test:no-timeout-needed — one test over newHTTPFixture, which bounds its own startup; per-request
// HTTP uses t.Context().
// Wiring layer: the composition root's platform-tenant resolver, pinned over real HTTP.

package host_test

import (
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// G2q m1: pins the newServer wiring of authn.PlatformTenant. The resolver reads the real platform
// tenant's id under the application role, and that id reaches the actor over real HTTP: a token whose
// OWN tenant is not the platform tenant (the fixture's synthetic operator; used here only to make the
// wiring observable) acting in the platform tenant via X-Tenant-Id gets the platform rule, so it cannot
// lift a platform staff member's managed revoke. Without the middleware in newServer the platform
// tenant would be treated as a company and the lift would succeed (204).
func TestPlatformTenantWiring_ResolverIdReachesTheActorOverHTTP(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	resolve := ports.NewPlatformTenantResolver(slog.New(slog.NewTextHandler(io.Discard, nil)), f.App)
	if got, err := resolve(t.Context()); got != "" || err != nil {
		t.Fatalf("before the platform tenant exists: %q, %v", got, err)
	}
	plat := f.RegisterPlatformTenant(t)
	if got, err := resolve(t.Context()); string(got) != plat.TenantID || err != nil {
		t.Fatalf("resolver id = %q, %v, want the registered platform tenant %q", got, err, plat.TenantID)
	}

	target := f.CreateMember(t, plat, "plat-target")
	p := permission.IdentityPermissions
	path := "/api/v1/users/" + target.MembershipID + "/permission-overrides"
	plant := f.AuthedJSON(t, http.MethodPatch, path, plat.AccessToken,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{p.Roles.Update}})
	if plant.Status >= 300 {
		t.Fatalf("platform owner revokes %s on a staff member: %d %s", p.Roles.Update, plant.Status, plant.Body)
	}

	op := f.MintPlatformTokenWith(t, nil, false) // synthetic own tenant, no role-write fact
	r := f.DoWithHeaders(t, http.MethodPatch, path, op,
		ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}}, hosttest.ScopeHdr(plat.TenantID))
	if r.Status != http.StatusForbidden || hosttest.ErrCodeOf(r) != "grant_exceeds_authority" {
		t.Errorf("lift of a managed revoke in the platform tenant via X-Tenant-Id: %d %s, want 403 grant_exceeds_authority", r.Status, r.Body)
	}
}
