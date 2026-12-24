package seed_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app/seed"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// PUR-I4, PUR-I13: the godown books goods in against an order and reads no money, only a manager releases a held
// bill, and accounts reads stock to pick the batch of a return.
func TestDefaultRoleCatalog_PurchaseSeparationOfDuties(t *testing.T) {
	t.Parallel()
	pu, stock := permission.IdentityPermissions.Purchase, permission.IdentityPermissions.Inventory.Stock.Read
	names := role.SystemRoles.Tenant
	for name, c := range map[string]struct{ holds, lacks []string }{
		names.DispatchExecutive: {[]string{pu.Suppliers.Read, pu.Receipts.Manage}, []string{pu.Receipts.Direct, pu.Bills.Read, pu.Payments.Read}},
		names.PurchaseExecutive: {[]string{pu.Orders.Manage}, []string{pu.Bills.Read, pu.Payments.Read, pu.Bills.AcceptVariance}},
		names.AccountsExecutive: {[]string{pu.Bills.Manage, stock}, []string{pu.Bills.AcceptVariance}},
		names.AccountsManager:   {[]string{pu.Bills.AcceptVariance}, nil},
		names.PurchaseManager:   {[]string{pu.Bills.AcceptVariance, pu.Receipts.Direct}, nil},
	} {
		at := slices.IndexFunc(seed.DefaultRoleCatalog(), func(s seed.RoleSpec) bool { return s.Name == name })
		if at < 0 {
			t.Fatalf("catalog missing %q", name)
		}
		got := seed.DefaultRoleCatalog()[at].Permissions
		for _, p := range c.holds {
			if !slices.Contains(got, p) {
				t.Errorf("%s lacks %s", name, p)
			}
		}
		for _, p := range c.lacks {
			if slices.Contains(got, p) {
				t.Errorf("%s holds %s", name, p)
			}
		}
	}
}
