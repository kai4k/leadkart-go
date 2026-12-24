package ports_test

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
)

// PBI-08: viewing a company does not grant its audit trail.
func TestRouteAuthz_TenantAuditNeedsItsOwnPermission(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	path := "/api/v1/tenants/" + azTenant + "/audit/events"
	if rec := azServe(t, azClaims(p.Tenants.View), "GET", path, "{}"); rec.Code != http.StatusForbidden {
		t.Errorf("identity.tenants.view only: status %d, want 403", rec.Code)
	}
	for name, c := range map[string][]string{"view_audit": {p.Tenants.ViewAudit}, "tenant.admin": {p.Meta.TenantAdmin}} {
		if rec := azServe(t, azClaims(c...), "GET", path, "{}"); !gatePassed(rec.Code) {
			t.Errorf("%s: status %d, want the gate to pass", name, rec.Code)
		}
	}
}
