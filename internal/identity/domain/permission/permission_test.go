package permission_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

func TestErrors_AreSentinels(t *testing.T) {
	t.Parallel()
	if !errors.Is(permission.ErrUnknown, permission.ErrUnknown) {
		t.Fatal("ErrUnknown not a sentinel")
	}
	if !errors.Is(permission.ErrEmpty, permission.ErrEmpty) {
		t.Fatal("ErrEmpty not a sentinel")
	}
	if !errors.Is(permission.ErrFormat, permission.ErrFormat) {
		t.Fatal("ErrFormat not a sentinel")
	}
}

func TestPermission_NilSafe(t *testing.T) {
	t.Parallel()
	var p *permission.Permission
	if p.Name() != "" {
		t.Fatal("nil.Name() should return empty")
	}
	if p.String() != "" {
		t.Fatal("nil.String() should return empty")
	}
}

func TestPermission_Equal(t *testing.T) {
	t.Parallel()
	var nilP *permission.Permission
	if !nilP.Equal(nil) {
		t.Fatal("nil.Equal(nil) should be true")
	}
}

func TestIdentityPermissions_Catalogue(t *testing.T) {
	t.Parallel()
	if permission.IdentityPermissions.Meta.TenantAdmin != "tenant.admin" {
		t.Fatalf("Meta.TenantAdmin: %q", permission.IdentityPermissions.Meta.TenantAdmin)
	}
	if permission.IdentityPermissions.Platform.TenantsManage != "platform.tenants.manage" {
		t.Fatalf("Platform.TenantsManage: %q", permission.IdentityPermissions.Platform.TenantsManage)
	}
	if permission.IdentityPermissions.Tenants.UpdateSettings != "identity.tenants.update_settings" {
		t.Fatalf("Tenants.UpdateSettings: %q", permission.IdentityPermissions.Tenants.UpdateSettings)
	}
	if permission.IdentityPermissions.Roles.Assign != "identity.roles.assign" {
		t.Fatalf("Roles.Assign: %q", permission.IdentityPermissions.Roles.Assign)
	}
	if permission.IdentityPermissions.Inventory.Catalog.Read != "inventory.catalog.read" {
		t.Fatalf("Inventory.Catalog.Read: %q", permission.IdentityPermissions.Inventory.Catalog.Read)
	}
	if permission.IdentityPermissions.Inventory.Catalog.Manage != "inventory.catalog.manage" {
		t.Fatalf("Inventory.Catalog.Manage: %q", permission.IdentityPermissions.Inventory.Catalog.Manage)
	}
	if permission.IdentityPermissions.Inventory.Stock.Read != "inventory.stock.read" {
		t.Fatalf("Inventory.Stock.Read: %q", permission.IdentityPermissions.Inventory.Stock.Read)
	}
	if permission.IdentityPermissions.Inventory.Stock.Manage != "inventory.stock.manage" {
		t.Fatalf("Inventory.Stock.Manage: %q", permission.IdentityPermissions.Inventory.Stock.Manage)
	}
	if permission.IdentityPermissions.Crm.Leads.Read != "crm.leads.read" {
		t.Fatalf("Crm.Leads.Read: %q", permission.IdentityPermissions.Crm.Leads.Read)
	}
	if permission.IdentityPermissions.Crm.Leads.Assign != "crm.leads.assign" {
		t.Fatalf("Crm.Leads.Assign: %q", permission.IdentityPermissions.Crm.Leads.Assign)
	}
	if permission.IdentityPermissions.Crm.Leads.Manage != "crm.leads.manage" {
		t.Fatalf("Crm.Leads.Manage: %q", permission.IdentityPermissions.Crm.Leads.Manage)
	}
	if permission.IdentityPermissions.Crm.Leads.ReadAll != "crm.leads.read_all" {
		t.Fatalf("Crm.Leads.ReadAll: %q", permission.IdentityPermissions.Crm.Leads.ReadAll)
	}
}

func TestFromConstant_ReturnsInternedInstance(t *testing.T) {
	t.Parallel()
	a := permission.FromConstant(permission.IdentityPermissions.Users.Create)
	b := permission.FromConstant(permission.IdentityPermissions.Users.Create)
	if a != b {
		t.Fatal("intern broken — different pointers for same constant")
	}
}

func TestFromConstant_PanicsOnUnknown(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic for unknown constant")
		}
	}()
	permission.FromConstant("not.a.real.permission")
}

func TestTryFromConstant_HitMissEmpty(t *testing.T) {
	t.Parallel()
	p, err := permission.TryFromConstant(" identity.users.create ")
	if err != nil || p.Name() != "identity.users.create" {
		t.Fatalf("trim hit: %v %q", err, p.Name())
	}
	if _, err := permission.TryFromConstant("nope.nope"); !errors.Is(err, permission.ErrUnknown) {
		t.Fatalf("want ErrUnknown got %v", err)
	}
	if _, err := permission.TryFromConstant("  "); !errors.Is(err, permission.ErrEmpty) {
		t.Fatalf("want ErrEmpty got %v", err)
	}
}

func TestCreate_KnownReturnsInternedUnknownReturnsFresh(t *testing.T) {
	t.Parallel()
	known, _ := permission.Create("identity.users.create")
	if known != permission.FromConstant(permission.IdentityPermissions.Users.Create) {
		t.Fatal("Create did not return interned for known input")
	}
	custom, err := permission.Create("custom.something")
	if err != nil {
		t.Fatalf("Create custom: %v", err)
	}
	if permission.IsKnown(custom.Name()) {
		t.Fatal("custom permission should not be in catalogue")
	}
}

func TestCreate_RejectsBadFormat(t *testing.T) {
	t.Parallel()
	tooLong := strings.Repeat("a", 110)
	for _, in := range []string{"", " ", "ab", "a$b.c", tooLong} {
		if _, err := permission.Create(in); err == nil {
			t.Fatalf("Create(%q) should fail", in)
		}
	}
}

func TestAll_NoDuplicates(t *testing.T) {
	t.Parallel()
	all := permission.All()
	if len(all) < 20 {
		t.Fatalf("All catalogue suspiciously small: %d", len(all))
	}
	seen := map[string]bool{}
	for _, p := range all {
		if seen[p.Name()] {
			t.Fatalf("dup: %q", p.Name())
		}
		seen[p.Name()] = true
	}
}

// The workbook importer's import permissions (ADR 0081; crm.customers.import, conformance design §4.3): one per owning module, in the
// closed catalogue, implied by tenant.admin (Company Owner, Administrator, Office Administrator).
func TestImportPermissions_Catalogue(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for got, want := range map[string]string{
		p.Purchase.Suppliers.Import: "purchase.suppliers.import",
		p.Inventory.Catalog.Import:  "inventory.catalog.import",
		p.Orders.Customers.Import:   "orders.customers.import",
		p.Crm.Customers.Import:      "crm.customers.import",
		p.Crm.Leads.Import:          "crm.leads.import",
	} {
		if got != want {
			t.Fatalf("permission %q, want %q", got, want)
		}
		if !permission.IsKnown(got) || !permission.ImpliedByTenantAdmin(got) {
			t.Fatalf("%s: known %v, implied by tenant.admin %v", got, permission.IsKnown(got), permission.ImpliedByTenantAdmin(got))
		}
	}
}

// GET /data-completeness (workbook importer Task 12, preflight M6) is gated by a concrete permission the
// web can check: implied by tenant.admin (the Company Owner, the Administrator, the Office
// Administrator), so no seeded role names it.
func TestDataCompletenessPermission_Catalogue(t *testing.T) {
	t.Parallel()
	name := permission.IdentityPermissions.Home.DataCompleteness.View
	if name != "home.data_completeness.view" {
		t.Fatalf("permission %q, want home.data_completeness.view", name)
	}
	if !permission.IsKnown(name) || !permission.ImpliedByTenantAdmin(name) {
		t.Fatalf("%s: known %v, implied by tenant.admin %v", name, permission.IsKnown(name), permission.ImpliedByTenantAdmin(name))
	}
}

func TestCatalogue_MarketplaceNames(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, n := range []string{
		"marketplace.leads.browse", "marketplace.leads.purchase", "marketplace.purchases.read", "marketplace.wallet.read",
		"platform.lead_entitlements.manage", "platform.marketplace_catalogue.manage", "crm.distribution_rules.manage",
	} {
		if !permission.IsKnown(n) {
			t.Errorf("%s must be a known permission", n)
		}
	}
	for _, n := range []string{"platform.marketplace.browse", "platform.marketplace.purchase", "platform.lead_credits.read", "platform.lead_credits.topup"} {
		if permission.IsKnown(n) {
			t.Errorf("%s must be retired", n)
		}
	}
	if p.Marketplace.Leads.Browse != "marketplace.leads.browse" || p.Crm.DistributionRules.Manage != "crm.distribution_rules.manage" {
		t.Fatal("accessors must carry the route-aligned names")
	}
}

// Reports and list export (ADR 0092): 19 company names, none reserved to the platform, so
// tenant.admin implies each and a member may ask for each.
func TestIdentityPermissions_ReportAndExportNames(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	names := map[string]string{
		p.Reports.Sales.View:        "reports.sales.view",
		p.Reports.Sales.Export:      "reports.sales.export",
		p.Reports.GST.View:          "reports.gst.view",
		p.Reports.GST.Export:        "reports.gst.export",
		p.Reports.Purchase.View:     "reports.purchase.view",
		p.Reports.Purchase.Export:   "reports.purchase.export",
		p.Crm.Leads.Export:          "crm.leads.export",
		p.Orders.Quotations.Export:  "orders.quotations.export",
		p.Orders.Orders.Export:      "orders.orders.export",
		p.Orders.Payments.Export:    "orders.payments.export",
		p.Orders.Invoices.Export:    "orders.invoices.export",
		p.Inventory.Catalog.Export:  "inventory.catalog.export",
		p.Inventory.Stock.Export:    "inventory.stock.export",
		p.Purchase.Suppliers.Export: "purchase.suppliers.export",
		p.Purchase.Orders.Export:    "purchase.orders.export",
		p.Purchase.Bills.Export:     "purchase.bills.export",
		p.Purchase.Payments.Export:  "purchase.payments.export",
		p.Purchase.Materials.Export: "purchase.materials.export",
		p.Purchase.JobWork.Export:   "purchase.jobwork.export",
	}
	if len(names) != 19 {
		t.Fatalf("%d distinct names, want 19", len(names))
	}
	for got, want := range names {
		if got != want {
			t.Errorf("name %q, want %q", got, want)
		}
		if !permission.IsKnown(got) || permission.IsPlatformReserved(got) || !permission.ImpliedByTenantAdmin(got) ||
			!permission.IsRequestable(got) || permission.PlatformEquivalents(got) != nil {
			t.Errorf("%q must be a known, requestable company permission with no platform twin", got)
		}
	}
}
