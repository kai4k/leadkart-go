package permission

import "slices"

// AdminTierRank is the least senior rank of the Administrator tier (role.HierarchyLevelAdmin; a
// test in identity/domain/authority pins the two together). Lower ranks are more senior.
const AdminTierRank = 10

// rankNone is the rank of a member with no authority (authority.RankNone).
const rankNone = 99

// adminTierOnly is the set. Every route and command that adds a member funnels
// through identity.users.create (POST /api/v1/users) or identity.users.import (the
// bulk import, plan 2026-12-07; it adds members too, so the same rule holds it). Tenant
// registration adds the first Company Owner of a NEW tenant and is operator-only
// behind platform.tenants.create; the bootstrap CLI is not a route. The company
// commerce settings joined it (owner ruling 2026-11-23, ADR 0070): only the
// company's Owner / Admin tier changes them, so company_settings.manage and
// company_settings.tax.manage are held and conferred only at that tier too. So are the
// workbook importer's import permissions (ADR 0081: purchase.suppliers.import,
// inventory.catalog.import, orders.customers.import; crm.customers.import with the customers
// kind, conformance design §4.3): an import moves a company's whole records in, which the
// spec gives the Company Owner and Admin by default.
func adminTierOnly() []string {
	p := IdentityPermissions
	return []string{p.Users.Create, p.Users.Import, p.CompanySettings.Manage, p.CompanySettings.TaxManage,
		p.Purchase.Suppliers.Import, p.Inventory.Catalog.Import, p.Orders.Customers.Import, p.Crm.Customers.Import, p.Crm.Leads.Import}
}

// AdminTierOnlyPermissions is the exact set of permissions that only the Administrator tier or
// above may hold or confer. The slice is a copy.
func AdminTierOnlyPermissions() []string { return adminTierOnly() }

// IsAdminTierOnly reports whether name is in [AdminTierOnlyPermissions].
func IsAdminTierOnly(name string) bool { return slices.Contains(adminTierOnly(), name) }

// MayHoldAtRank reports whether a member of the given rank may hold name: every name outside the
// set, and the names in it only at rank <= AdminTierRank.
func MayHoldAtRank(rank int, name string) bool {
	return !IsAdminTierOnly(name) || rank <= AdminTierRank
}

// MayHoldAtClaim is [MayHoldAtRank] for the optional rank claim of a token: absent or out of range
// is no authority (never owner), so an admin-tier-only name fails closed.
func MayHoldAtClaim(claim *int, name string) bool {
	rank := rankNone
	if claim != nil && *claim >= 0 && *claim <= rankNone {
		rank = *claim
	}
	return MayHoldAtRank(rank, name)
}
