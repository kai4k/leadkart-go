package ports_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app"
)

const foreignCompany = "0190a000-0000-7000-8000-0000000000fe"

// A company token never passes a platform route, whatever it holds, whatever is_platform claims
// without the platform slug, and whatever company X-Tenant-Id names.
func TestPlatformRoutes_RefuseACompanyToken(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	perms := []string{
		p.Meta.TenantAdmin, p.Platform.UsersView, p.Platform.UsersManage, p.Platform.TenantsView,
		p.Platform.TenantsCreate, p.Platform.ImpersonationManage, p.Platform.AuditView,
		p.Tenants.Suspend, p.Tenants.Activate,
	}
	person, request := "/api/v1/platform/persons/"+azOther, "/api/v1/platform/email-change-requests/"+azOther
	routes := []struct{ method, path string }{
		{"POST", "/api/v1/tenants"},
		{"POST", "/api/v1/tenants/" + azTenant + "/suspend"},
		{"POST", "/api/v1/tenants/" + azTenant + "/activate"},
		{"GET", "/api/v1/platform/tenants"},
		{"GET", "/api/v1/platform/persons"},
		{"GET", person},
		{"GET", person + "/memberships"},
		{"PATCH", person + "/profile"},
		{"POST", person + "/global-suspend"},
		{"POST", person + "/lift-global-suspension"},
		{"POST", person + "/password-resets"},
		{"POST", person + "/mfa-resets"},
		{"PUT", person + "/email"},
		{"GET", "/api/v1/platform/email-change-requests"},
		{"GET", request},
		{"POST", request + "/approve"},
		{"POST", request + "/deny"},
		{"POST", "/api/v1/platform/impersonation/sessions"},
		{"GET", "/api/v1/platform/impersonation/sessions"},
		{"DELETE", "/api/v1/platform/impersonation/sessions/" + azOther},
		{"GET", "/api/v1/platform/audit/access"},
		{"GET", "/api/v1/platform/stats"},
	}
	for _, rt := range routes {
		for _, c := range []struct {
			name    string
			flag    bool
			headers [][2]string
		}{
			{name: "company token"},
			{name: "foreign X-Tenant-Id", headers: [][2]string{{authn.TenantScopeHeader, foreignCompany}}},
			{name: "is_platform without the platform slug", flag: true},
		} {
			claims := azClaims(perms...)
			claims.IsPlatform = c.flag
			rec := azServeApp(t, app.Application{}, claims, rt.method, rt.path, "{}", c.headers...)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s (%s): status %d body %s, want 403", rt.method, rt.path, c.name, rec.Code, rec.Body.String())
			}
		}
	}
}

// Staff never reset, edit or decide a member's sign-in through a company route scoped to it: they
// use the platform routes.
func TestAccountRecoveryRoutes_RefuseAForeignTenantScope(t *testing.T) {
	t.Parallel()
	staff := azClaims(permission.IdentityPermissions.Meta.TenantAdmin)
	staff.TenantSlug, staff.IsPlatform = authn.PlatformTenantSlug, true
	user, request := "/api/v1/users/"+azOther, "/api/v1/email-change-requests/"+azOther
	for _, rt := range []struct{ method, path string }{
		{"POST", user + "/password-resets"},
		{"PUT", user + "/email"},
		{"POST", "/api/v1/email-change-requests"},
		{"GET", "/api/v1/email-change-requests"},
		{"GET", request},
		{"POST", request + "/approve"},
		{"POST", request + "/deny"},
		{"POST", request + "/cancel"},
	} {
		rec := azServeApp(t, app.Application{}, staff, rt.method, rt.path, "{}",
			[2]string{authn.TenantScopeHeader, foreignCompany}, [2]string{authn.TenantScopeReasonHeader, "support ticket 123"})
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "tenant_scope_not_supported") {
			t.Errorf("%s %s: status %d body %s, want 403 tenant_scope_not_supported", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
}
