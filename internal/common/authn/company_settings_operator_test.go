package authn_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// C5-2: inside a company (X-Tenant-Id) a LeadKart operator who holds platform.tenants.view (or .manage)
// reads the company's commerce policy; no platform permission writes it; a member of another company
// reads nothing there.
func TestCompanySettingsRead_OperatorInsideACompany(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	const company = "0190a000-0000-7000-8000-0000000000b1"
	op := func(perms ...string) *tokenclaims.Claims {
		return &tokenclaims.Claims{TenantID: tenantA, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, Permissions: perms}
	}
	cases := []struct {
		name string
		c    *tokenclaims.Claims
		perm string
		want bool
	}{
		{"operator with platform.tenants.view reads", op(p.Platform.TenantsView), p.CompanySettings.Read, true},
		{"operator with platform.tenants.manage reads", op(p.Platform.TenantsManage), p.CompanySettings.Read, true},
		{"operator with no platform permission does not", op(), p.CompanySettings.Read, false},
		{"operator never writes the policy", op(p.Platform.TenantsView, p.Platform.TenantsManage), p.CompanySettings.Manage, false},
		{"operator never writes the tax rules", op(p.Platform.TenantsView, p.Platform.TenantsManage), p.CompanySettings.TaxManage, false},
		{"a member of another company does not read", &tokenclaims.Claims{TenantID: tenantA, TenantSlug: "acme", Permissions: []string{p.CompanySettings.Read}}, p.CompanySettings.Read, false},
	}
	for _, tc := range cases {
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), tc.c), company)
		if got := authn.Satisfies(ctx, tc.perm); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
