package authn_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// Every kind is run by its owning module's import permission (design 2026-12-12 §4.3, D5).
func TestImportPermission_EveryKindHasItsModulesPermission(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	want := map[bulkimport.Kind]string{
		bulkimport.KindUsers:              p.Users.Import,
		bulkimport.KindSuppliers:          p.Purchase.Suppliers.Import,
		bulkimport.KindOpeningPayables:    p.Purchase.Suppliers.Import,
		bulkimport.KindProducts:           p.Inventory.Catalog.Import,
		bulkimport.KindBatches:            p.Inventory.Catalog.Import,
		bulkimport.KindCustomers:          p.Crm.Customers.Import,
		bulkimport.KindLeads:              p.Crm.Leads.Import,
		bulkimport.KindLeadFollowUps:      p.Crm.Leads.Import,
		bulkimport.KindCustomerAccounts:   p.Orders.Customers.Import,
		bulkimport.KindOpeningReceivables: p.Orders.Customers.Import,
		bulkimport.KindPlatformContacts:   p.PlatformUnverifiedContacts.Manage,
	}
	for _, k := range bulkimport.Kinds() {
		got, ok := authn.ImportPermission(k)
		if !ok || got != want[k] {
			t.Errorf("ImportPermission(%s) = %q, %v; want %q", k, got, ok, want[k])
		}
		if !permission.IsKnown(got) {
			t.Errorf("ImportPermission(%s) = %q, not in the permission catalogue", k, got)
		}
	}
	if got, ok := authn.ImportPermission("opening_bills"); ok {
		t.Errorf("ImportPermission(opening_bills) = %q, want none", got)
	}
}

// The cascade of a retry releases rows only of the kinds the caller may import: each kind is gated by its
// module's import permission, and nothing is importable without claims.
func TestImportableKinds_FollowTheCallersImportPermissions(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for name, tc := range map[string]struct {
		perms []string
		want  []bulkimport.Kind
	}{
		"orders only":      {[]string{p.Orders.Customers.Import}, []bulkimport.Kind{bulkimport.KindCustomerAccounts, bulkimport.KindOpeningReceivables}},
		"crm and orders":   {[]string{p.Crm.Customers.Import, p.Orders.Customers.Import}, []bulkimport.Kind{bulkimport.KindCustomers, bulkimport.KindCustomerAccounts, bulkimport.KindOpeningReceivables}},
		"purchase":         {[]string{p.Purchase.Suppliers.Import}, []bulkimport.Kind{bulkimport.KindSuppliers, bulkimport.KindOpeningPayables}},
		"catalogue":        {[]string{p.Inventory.Catalog.Import}, []bulkimport.Kind{bulkimport.KindProducts, bulkimport.KindBatches}},
		"no import at all": {nil, nil},
	} {
		admin := 10 // the import permissions are held at the Administrator tier or above
		claims := &jwt.Claims{TenantID: tenantA, MembershipID: uuid.NewString(), Rank: &admin, Permissions: tc.perms}
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), claims), tenancy.ID(tenantA))
		if got := authn.ImportableKinds(ctx); !slices.Equal(got, tc.want) {
			t.Errorf("%s: ImportableKinds = %v, want %v", name, got, tc.want)
		}
	}
	if got := authn.ImportableKinds(t.Context()); len(got) != 0 {
		t.Errorf("no claims: ImportableKinds = %v, want none", got)
	}
}
