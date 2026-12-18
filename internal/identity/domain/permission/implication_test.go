package permission_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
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
		{p.Marketplace.Leads.Purchase, true}, {p.Marketplace.Wallet.Read, true},
		{p.Meta.TenantAdmin, false},
		{p.Platform.TenantsView, false}, {p.Platform.UsersManage, false}, {p.Platform.RolesManage, false},
		{p.Platform.ImpersonationManage, false}, {p.Platform.TenantsOwnership, false},
		{p.PlatformUnverifiedContacts.Manage, false}, {p.PlatformLeadEntitlements.Manage, false},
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

// ADR 0076: the three new keys are in the catalogue under their wire names, and
// platform.audit.view is platform-reserved.
func TestADR0076Keys_WireNamesAndReservation(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for got, want := range map[string]string{
		p.Crm.Leads.ReadUnassigned: "crm.leads.read_unassigned",
		p.Tasks.WorkItems.ReadTeam: "tasks.work_items.read_team",
		p.Platform.AuditView:       "platform.audit.view",
	} {
		if got != want || !permission.IsKnown(got) {
			t.Errorf("key %q: want %q, known=%v", got, want, permission.IsKnown(got))
		}
	}
	if !permission.IsPlatformReserved(p.Platform.AuditView) {
		t.Error("platform.audit.view must be platform-reserved")
	}
	if permission.IsPlatformReserved(p.Crm.Leads.ReadUnassigned) || permission.IsPlatformReserved(p.Tasks.WorkItems.ReadTeam) {
		t.Error("tenant-plane scope keys must not be platform-reserved")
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
		p.Users.View: false, p.Crm.Leads.Read: false, "not.a.permission": false, "": false,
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

// platform.impersonation.manage opens POST/GET/DELETE /platform/impersonation/sessions
// and so mints a tenant.admin token for any tenant. It is in the catalogue, is
// platform-reserved (tenant.admin never implies it), and is not the platform
// equivalent of any tenant-plane permission, so no tenant permission can stand in for it.
func TestImpersonationManage_IsReservedAndStandsAlone(t *testing.T) {
	t.Parallel()
	name := permission.IdentityPermissions.Platform.ImpersonationManage
	if name != "platform.impersonation.manage" || !permission.IsKnown(name) {
		t.Fatalf("catalogue entry %q known=%v, want platform.impersonation.manage in the catalogue", name, permission.IsKnown(name))
	}
	if !permission.IsPlatformReserved(name) || permission.ImpliedByTenantAdmin(name) || permission.IsRequestable(name) {
		t.Errorf("reserved=%v impliedByTenantAdmin=%v requestable=%v, want true false false",
			permission.IsPlatformReserved(name), permission.ImpliedByTenantAdmin(name), permission.IsRequestable(name))
	}
	for _, p := range permission.All() {
		if slices.Contains(permission.PlatformEquivalents(p.Name()), name) {
			t.Errorf("%s lists %s among its platform equivalents", p.Name(), name)
		}
	}
}

// platform.tenants.ownership gates changing who OWNS a customer tenant from
// outside it (ADR 0069 R3 amendment). It is declared exactly like
// platform.impersonation.manage: in the catalogue, platform-reserved (tenant.admin
// never implies it), not requestable, no tenant-plane equivalent.
func TestTenantsOwnership_IsReservedAndStandsAlone(t *testing.T) {
	t.Parallel()
	name := permission.IdentityPermissions.Platform.TenantsOwnership
	if name != "platform.tenants.ownership" || !permission.IsKnown(name) {
		t.Fatalf("catalogue entry %q known=%v, want platform.tenants.ownership in the catalogue", name, permission.IsKnown(name))
	}
	if !permission.IsPlatformReserved(name) || permission.ImpliedByTenantAdmin(name) || permission.IsRequestable(name) {
		t.Errorf("reserved=%v impliedByTenantAdmin=%v requestable=%v, want true false false",
			permission.IsPlatformReserved(name), permission.ImpliedByTenantAdmin(name), permission.IsRequestable(name))
	}
	for _, p := range permission.All() {
		if slices.Contains(permission.PlatformEquivalents(p.Name()), name) {
			t.Errorf("%s lists %s among its platform equivalents", p.Name(), name)
		}
	}
}

// The bulk import of members has the same platform door as adding one member: LeadKart staff
// holding platform.users.create or platform.users.manage, inside the operator scope.
func TestPlatformEquivalents_UsersImport(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	want := []string{p.Platform.UsersCreate, p.Platform.UsersManage}
	if got := permission.PlatformEquivalents(p.Users.Import); !slices.Equal(got, want) {
		t.Fatalf("PlatformEquivalents(%q) = %v, want %v", p.Users.Import, got, want)
	}
}

// LeadKart staff read a company's data completeness inside its scope through the company-view
// permissions, as they read its commerce policy (Task 12: "the platform equivalent of tenant.view").
func TestPlatformEquivalents_DataCompleteness(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	want := []string{p.Platform.TenantsView, p.Platform.TenantsManage}
	if got := permission.PlatformEquivalents(p.Home.DataCompleteness.View); !slices.Equal(got, want) {
		t.Fatalf("PlatformEquivalents(%q) = %v, want %v", p.Home.DataCompleteness.View, got, want)
	}
}

func TestPlatformReserved_EntitlementsAndCatalogue(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, n := range []string{p.PlatformLeadEntitlements.Manage, p.PlatformMarketplaceCatalogue.Manage} {
		if !permission.IsPlatformReserved(n) {
			t.Errorf("%s must be platform-reserved", n)
		}
	}
	for _, n := range []string{p.Marketplace.Leads.Browse, p.Marketplace.Leads.Purchase, p.Marketplace.Purchases.Read, p.Marketplace.Wallet.Read} {
		if permission.IsPlatformReserved(n) {
			t.Errorf("%s is a tenant-plane name", n)
		}
	}
}

func TestImpliedByTenantAdmin_MarketplaceNames(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, n := range []string{p.Marketplace.Leads.Browse, p.Marketplace.Leads.Purchase, p.Marketplace.Purchases.Read, p.Marketplace.Wallet.Read} {
		if !permission.ImpliedByTenantAdmin(n) {
			t.Errorf("tenant.admin must imply %s", n)
		}
	}
	for _, n := range []string{p.PlatformLeadEntitlements.Manage, p.PlatformMarketplaceCatalogue.Manage} {
		if permission.ImpliedByTenantAdmin(n) {
			t.Errorf("tenant.admin must not imply %s", n)
		}
	}
}
