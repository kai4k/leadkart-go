package authn

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

// ImportPermission is the permission that runs kind's import, its owning module's (design 2026-12-12
// §4.3, D5): the one the kind's bulk and retry routes are gated by, the one that reads its imports and
// inbox rows, and the one a retry's cascade into the kind needs ([ImportableKinds]). False for a kind
// outside [bulkimport.Kinds]. The one kind → permission table: every module's ports read it here.
func ImportPermission(kind bulkimport.Kind) (string, bool) {
	p := permission.IdentityPermissions
	switch kind {
	case bulkimport.KindUsers:
		return p.Users.Import, true
	case bulkimport.KindSuppliers, bulkimport.KindOpeningPayables:
		return p.Purchase.Suppliers.Import, true
	case bulkimport.KindProducts, bulkimport.KindBatches:
		return p.Inventory.Catalog.Import, true
	case bulkimport.KindCustomers:
		return p.Crm.Customers.Import, true
	case bulkimport.KindLeads, bulkimport.KindLeadFollowUps:
		return p.Crm.Leads.Import, true
	case bulkimport.KindCustomerAccounts, bulkimport.KindOpeningReceivables:
		return p.Orders.Customers.Import, true
	case bulkimport.KindPlatformContacts:
		return p.PlatformUnverifiedContacts.Manage, true
	}
	return "", false
}

// ImportableKinds are the kinds the caller on ctx may import ([ImportPermission], [Satisfies]), in
// [bulkimport.Kinds] order: a retry's cascade releases the rows waiting on what it lands only for these
// (design §4.2.3; bulkimporthttp.Importable). Empty without claims.
func ImportableKinds(ctx context.Context) []bulkimport.Kind {
	var out []bulkimport.Kind
	for _, k := range bulkimport.Kinds() {
		if perm, ok := ImportPermission(k); ok && Satisfies(ctx, perm) {
			out = append(out, k)
		}
	}
	return out
}
