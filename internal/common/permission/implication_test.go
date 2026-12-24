package permission_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
)

// A hand-over receiver is judged by Holds: the name itself, or tenant.admin where it implies it.
func TestHolds_NamedOrImpliedByTenantAdmin(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	cases := []struct {
		set  []string
		name string
		want bool
	}{
		{[]string{p.Crm.Leads.Manage}, p.Crm.Leads.Manage, true},
		{[]string{p.Meta.TenantAdmin}, p.Crm.Leads.Manage, true},
		{[]string{p.Meta.TenantAdmin}, p.Tasks.WorkItems.Manage, true},
		{[]string{p.Meta.TenantAdmin}, p.Platform.AuditView, false},
		{[]string{p.Crm.Leads.Read}, p.Crm.Leads.Manage, false},
		{nil, p.Crm.Leads.Manage, false},
	}
	for _, c := range cases {
		if got := permission.Holds(c.set, c.name); got != c.want {
			t.Errorf("Holds(%v, %q) = %v, want %v", c.set, c.name, got, c.want)
		}
	}
}

func TestImpliedByTenantAdmin(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	cases := []struct {
		name string
		want bool
	}{
		{p.Users.View, true}, {p.Users.UpdatePermissions, true}, {p.Roles.Assign, true},
		{p.Tenants.Update, true}, {p.Tenants.UpdateSettings, true},
		{p.Crm.Leads.ReadAll, true}, {p.Inventory.Stock.Manage, true},
		// ADR 0076 scope permissions: tenant.admin implies the two tenant-plane ones,
		// never the platform-reserved audit view.
		{p.Crm.Leads.ReadUnassigned, true}, {p.Tasks.WorkItems.ReadTeam, true},
		{p.Platform.AuditView, false},
		{p.Marketplace.Leads.Browse, true}, {p.Marketplace.Leads.Purchase, true},
		{p.Marketplace.Purchases.Read, true}, {p.Marketplace.Wallet.Read, true},
		{p.Meta.TenantAdmin, false},
		{p.Platform.TenantsView, false}, {p.Platform.UsersManage, false}, {p.Platform.RolesManage, false},
		{p.Platform.ImpersonationManage, false}, {p.Platform.TenantsOwnership, false},
		{p.PlatformUnverifiedContacts.Manage, false}, {p.PlatformLeadEntitlements.Manage, false},
		{p.PlatformMarketplaceCatalogue.Manage, false},
		{p.Tenants.Suspend, false}, {p.Tenants.Activate, false},
		{"not.a.permission", false}, {"", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := permission.ImpliedByTenantAdmin(tc.name); got != tc.want {
				t.Fatalf("ImpliedByTenantAdmin(%q) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestPlatformEquivalents(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	cases := []struct {
		name string
		want []string
	}{
		{p.Users.View, []string{p.Platform.UsersView, p.Platform.UsersManage}},
		{p.Users.Create, []string{p.Platform.UsersCreate, p.Platform.UsersManage}},
		{p.Users.Deactivate, []string{p.Platform.UsersManage}},
		{p.Roles.View, []string{p.Platform.RolesView, p.Platform.RolesManage}},
		{p.Roles.Assign, []string{p.Platform.RolesManage}},
		{p.Tenants.View, []string{p.Platform.TenantsView, p.Platform.TenantsManage}},
		{p.Tenants.UpdateSettings, []string{p.Platform.TenantsManage}},
		{p.Users.Import, []string{p.Platform.UsersCreate, p.Platform.UsersManage}},
		{p.Home.DataCompleteness.View, []string{p.Platform.TenantsView, p.Platform.TenantsManage}},
		{p.Crm.Leads.Read, nil},
		// C5-2: an operator reads a company's commerce policy under the company-view permissions, never writes it
		{p.CompanySettings.Read, []string{p.Platform.TenantsView, p.Platform.TenantsManage}},
		{p.CompanySettings.Manage, nil},
		{p.CompanySettings.TaxManage, nil},
		// Impersonation has no tenant-plane twin: no tenant permission maps onto it.
		{p.Platform.ImpersonationManage, nil},
		// Ownership has no tenant-plane twin either.
		{p.Platform.TenantsOwnership, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := permission.PlatformEquivalents(tc.name); !slices.Equal(got, tc.want) {
				t.Fatalf("PlatformEquivalents(%q) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestIsPlatformReserved(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for name, want := range map[string]bool{
		p.Meta.TenantAdmin: true, p.Platform.TenantsManage: true, p.Tenants.Suspend: true,
		p.PlatformLeadEntitlements.Manage: true, p.Platform.ImpersonationManage: true, p.Platform.TenantsOwnership: true,
		p.PlatformMarketplaceCatalogue.Manage: true, p.Platform.AuditView: true,
		p.Users.View: false, p.Crm.Leads.Read: false, p.Crm.Leads.ReadUnassigned: false, p.Tasks.WorkItems.ReadTeam: false,
		p.Marketplace.Leads.Browse: false, p.Marketplace.Leads.Purchase: false,
		p.Marketplace.Purchases.Read: false, p.Marketplace.Wallet.Read: false, "not.a.permission": false, "": false,
	} {
		if got := permission.IsPlatformReserved(name); got != want {
			t.Errorf("IsPlatformReserved(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestPlatformEquivalents_ReturnsCopy(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	first := permission.PlatformEquivalents(p.Users.View)
	first[0] = "tampered"
	if got := permission.PlatformEquivalents(p.Users.View); got[0] != p.Platform.UsersView {
		t.Fatalf("shared state mutated: %v", got)
	}
}

// Platform names that open one door each: in the catalogue under their wire name, reserved (tenant.admin
// never implies them, nobody can request them) and no tenant permission stands in for them
// (ADR 0069 R3, ADR 0076).
func TestPlatformKeys_AreReservedAndStandAlone(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Platform
	for got, want := range map[string]string{
		p.ImpersonationManage: "platform.impersonation.manage",
		p.TenantsOwnership:    "platform.tenants.ownership",
		p.AuditView:           "platform.audit.view",
	} {
		if got != want || !permission.IsKnown(got) {
			t.Errorf("key %q: want %q, known=%v", got, want, permission.IsKnown(got))
		}
		if !permission.IsPlatformReserved(got) || permission.ImpliedByTenantAdmin(got) || permission.IsRequestable(got) {
			t.Errorf("%q: reserved=%v impliedByTenantAdmin=%v requestable=%v, want true false false", got,
				permission.IsPlatformReserved(got), permission.ImpliedByTenantAdmin(got), permission.IsRequestable(got))
		}
		for _, other := range permission.All() {
			if slices.Contains(permission.PlatformEquivalents(other.Name()), got) {
				t.Errorf("%s lists %s among its platform equivalents", other.Name(), got)
			}
		}
	}
}
