package permission_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
)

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

func TestCatalogue_MarketplaceNames(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, n := range []string{
		"marketplace.leads.browse", "marketplace.leads.purchase", "marketplace.purchases.read", "marketplace.wallet.read",
		"platform.lead_entitlements.manage", "platform.marketplace_catalogue.manage", "crm.distribution_rules.manage",
		"crm.lead_settings.manage", "crm.campaigns.manage",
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

// ADR 0081: every kind has its own import key.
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

// Company-plane names added after the first catalogue: the completeness check and
// reports/export (ADR 0092). Each is known, implied by tenant.admin and requestable; only the completeness
// check has a platform twin.
func TestCatalogue_CompanyNames(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, c := range []struct{ got, want string }{
		{p.Home.DataCompleteness.View, "home.data_completeness.view"},
		{p.Crm.Leads.ReadUnassigned, "crm.leads.read_unassigned"},
		{p.Tasks.WorkItems.ReadTeam, "tasks.work_items.read_team"},
		{p.Reports.Sales.View, "reports.sales.view"},
		{p.Reports.Sales.Export, "reports.sales.export"},
		{p.Reports.GST.View, "reports.gst.view"},
		{p.Reports.GST.Export, "reports.gst.export"},
		{p.Reports.Purchase.View, "reports.purchase.view"},
		{p.Reports.Purchase.Export, "reports.purchase.export"},
		{p.Reports.Stock.View, "reports.stock.view"},
		{p.Reports.Stock.Export, "reports.stock.export"},
		{p.Reports.Dispatch.View, "reports.dispatch.view"},
		{p.Reports.Dispatch.Export, "reports.dispatch.export"},
		{p.Reports.CRM.View, "reports.crm.view"},
		{p.Reports.CRM.Export, "reports.crm.export"},
		{p.Reports.Performance.Export, "reports.performance.export"},
		{p.Reports.Leaderboard.View, "reports.leaderboard.view"},
		{p.Reports.Growth.View, "reports.growth.view"},
		{p.Reports.Marketplace.View, "reports.marketplace.view"},
		{p.Reports.Marketplace.Export, "reports.marketplace.export"},
		{p.Crm.Leads.Export, "crm.leads.export"},
		{p.Orders.Quotations.Export, "orders.quotations.export"},
		{p.Orders.Orders.Export, "orders.orders.export"},
		{p.Orders.Payments.Export, "orders.payments.export"},
		{p.Orders.Invoices.Export, "orders.invoices.export"},
		{p.Inventory.Catalog.Export, "inventory.catalog.export"},
		{p.Inventory.Stock.Export, "inventory.stock.export"},
		{p.Purchase.Suppliers.Export, "purchase.suppliers.export"},
		{p.Purchase.Orders.Export, "purchase.orders.export"},
		{p.Purchase.Bills.Export, "purchase.bills.export"},
		{p.Purchase.Payments.Export, "purchase.payments.export"},
		{p.Purchase.Materials.Export, "purchase.materials.export"},
		{p.Purchase.JobWork.Export, "purchase.jobwork.export"},
	} {
		if c.got != c.want {
			t.Errorf("name %q, want %q", c.got, c.want)
		}
		if !permission.IsKnown(c.got) || permission.IsPlatformReserved(c.got) || !permission.ImpliedByTenantAdmin(c.got) ||
			!permission.IsRequestable(c.got) ||
			(permission.PlatformEquivalents(c.got) != nil) != (c.got == p.Home.DataCompleteness.View) {
			t.Errorf("%q must be a known, requestable company permission; only completeness has a platform twin", c.got)
		}
	}
}
