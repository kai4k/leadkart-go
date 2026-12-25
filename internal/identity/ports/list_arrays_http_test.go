package ports_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy/rolehierarchytest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// The web client's schema requires these arrays: an empty list is [] and never null.
func TestLists_AnEmptyListIsAnArray(t *testing.T) {
	t.Parallel()
	users := statusListApp(t, membershiptest.NewFakeRepository(), &handoverProbe{})
	var roles, sessions app.Application
	roles.Queries.ListRoles = query.NewListRolesHandler(roletest.NewFakeRepository(), rolehierarchytest.NewFakeRepository())
	sessions.Queries.ListSessions = query.NewListSessionsHandler(refreshtokentest.NewFakeRepository())
	var tenants, impersonations app.Application
	noTenants := tenanttest.NewFakeRepository()
	tenants.Queries.ListTenantsPage = query.NewListTenantsPageHandler(noTenants, companylicencetest.NewFakeRepository(), lookupClock)
	impersonations.Queries.ListImpersonationSessions = query.NewListImpersonationSessionsHandler(identitytest.NewImpersonationMemoryStore(lookupClock), noTenants)

	for _, c := range []struct {
		a          app.Application
		perm, path string
		want       string
	}{
		{users, permission.IdentityPermissions.Users.View, "/api/v1/users", `"users":[]`},
		{roles, permission.IdentityPermissions.Roles.View, "/api/v1/roles", `"roles":[]`},
		{sessions, "", "/api/v1/auth/sessions", `"sessions":[]`},
		{approverQueueApp(), "", "/api/v1/permission-requests?role=approver", `"requests":[]`},
		{tenants, permission.IdentityPermissions.Platform.TenantsView, "/api/v1/platform/tenants", `"tenants":[]`},
		{impersonations, permission.IdentityPermissions.Platform.ImpersonationManage, "/api/v1/platform/impersonation/sessions", `"sessions":[]`},
	} {
		claims := nobodyDecides()
		if c.perm != "" {
			claims = azClaims(c.perm)
		}
		if strings.HasPrefix(c.path, "/api/v1/platform/") {
			claims.TenantSlug, claims.IsPlatform = authn.PlatformTenantSlug, true
		}
		rec := azServeApp(t, c.a, claims, http.MethodGet, c.path, "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("GET %s: %d %s, want %s", c.path, rec.Code, rec.Body.String(), c.want)
		}
	}
}
