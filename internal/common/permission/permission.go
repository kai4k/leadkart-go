// Package permission defines the Permission value object and the
// closed-set IdentityPermissions catalogue.
package permission

import (
	"errors"
	"fmt"
	"strings"
)

// Permission name length bounds (mirror of .NET parent's
// Permission.cs Create validator). Open-format input via [Create]
// must satisfy NameMinLength ≤ len(trimmed) ≤ NameMaxLength.
const (
	NameMinLength = 3
	NameMaxLength = 100
)

// ErrUnknown is the sentinel returned when an input string does not
// match any catalogue entry. HTTP layer maps to 400 with code
// `permission_unknown`.
var ErrUnknown = errors.New("permission: unknown name")

// ErrEmpty is returned for empty / whitespace-only input.
var ErrEmpty = errors.New("permission: name required")

// ErrFormat is returned for charset / length-bound failures.
var ErrFormat = errors.New("permission: invalid format")

// Permission is a value object — comparable by Name. Identity-equality
// holds for any two pointers obtained from the intern table.
type Permission struct {
	name string
}

// Name returns the canonical wire-string form. Nil-safe.
func (p *Permission) Name() string {
	if p == nil {
		return ""
	}
	return p.name
}

// String implements fmt.Stringer for log + error formatting.
func (p *Permission) String() string { return p.Name() }

// Equal reports whether two permissions are the same. Pointer equality
// for interned instances; name compare otherwise. nil == nil is true.
func (p *Permission) Equal(other *Permission) bool {
	if p == other {
		return true
	}
	if p == nil || other == nil {
		return false
	}
	return p.name == other.name
}

type metaPermissions struct {
	TenantAdmin string
	// RequestPermissionElevation lets a Membership submit an ADR 0055
	// permission-elevation request. Granted to every regular user by
	// default — the act of asking carries no authority by itself; the
	// approval flow is where authority is conferred.
	RequestPermissionElevation string
}
type platformPermissions struct {
	TenantsView, TenantsCreate, TenantsManage string
	UsersView, UsersCreate, UsersManage       string
	RolesView, RolesManage                    string
	// AuditView reads the platform-access trail (GET /platform/audit/access, ADR 0076 P5).
	// Platform-reserved: tenant.admin never implies it.
	AuditView string
	// ImpersonationManage opens, lists and ends impersonation sessions
	// (POST/GET/DELETE /platform/impersonation/sessions). A session mints a
	// tenant.admin token for any tenant, so it is its own permission: being
	// allowed to edit tenants (TenantsManage) must not imply it. Platform-
	// reserved, and no tenant-plane permission maps onto it.
	ImpersonationManage string
	// TenantsOwnership changes who OWNS a customer tenant from outside it: assigning
	// or revoking the Company Owner role, conferring or removing tenant.admin
	// (by role or override) and deactivating an owner. The cross-tenant operator
	// exemption (platform.users.manage / platform.roles.manage) covers day-to-day
	// repair but not ownership. Platform-reserved, never implied by tenant.admin,
	// not requestable, no tenant-plane equivalent, granted to no seeded role.
	TenantsOwnership string
}
type tenantsPermissions struct {
	View, ViewAudit, Update, UpdateSettings, Suspend, Activate string
}
type usersPermissions struct {
	View, Create, Update, Deactivate, Reactivate, Unlock, UpdatePermissions string
	// Import adds members in bulk from a file (plan 2026-12-07): admin-tier only, like Create.
	Import     string
	Employment usersEmploymentPermissions
}

// usersEmploymentPermissions: the employment record (joining date, employment type) of a member.
type usersEmploymentPermissions struct{ Manage string }

// peoplePermissions is the People module (roadmap P-1 to P-4): attendance, leave, daily reports,
// monthly reviews and the module's setup. _team widens to the reporting subtree, _all to the company.
type peoplePermissions struct {
	Attendance peopleAttendancePermissions
	Leave      peopleLeavePermissions
	Reports    peopleReportsPermissions
	Reviews    peopleReviewsPermissions
	Configure  string
}
type peopleAttendancePermissions struct{ Record, ReadTeam, ReadAll, Manage, ManageAll, Export string }
type peopleLeavePermissions struct{ Apply, ReadTeam, ReadAll, Approve, ApproveAll, Export string }
type peopleReportsPermissions struct{ Submit, ReadTeam, ReadAll, Review, Export string }
type peopleReviewsPermissions struct{ ReadTeam, ReadAll, Write string }

type rolesPermissions struct {
	// Approve is the manager-approval permission introduced in ADR 0055.
	// Held by managers / role-leads so they can approve permission-
	// elevation requests submitted by their direct reports. Platform
	// operators ALSO satisfy this gate via is_platform=true so they
	// can approve requests for orphan / root memberships with no manager.
	// Manage gates deactivating and reactivating a role (ADR 0073: roles are never deleted); it is
	// held exactly where identity.roles.delete was (the permission it replaced).
	View, Create, Update, Manage, Assign, Revoke, Approve string
}

// crmLeadsPermissions cover the CRM lead-management surface introduced
// in ADR 0060 (CRM Slice 1). Per BRD §6.3 + §4.9: Read held by every
// sales-tier role; Assign by SalesManager/CompanyOwner/OfficeAdministrator;
// Manage by the assigned SalesExecutive + SalesManager + CompanyOwner;
// ReadAll overrides the per-handler "only my assigned leads" filter
// (Auth0 "read:any" canon) — held by SalesManager + CompanyOwner.
//
// ReadTeam (ADR 0075) widens the "only my assigned leads" filter to the caller's own plus
// everyone under them in the reporting hierarchy; ReadAll widens it to the company.
//
// ReadUnassigned (ADR 0076 V5) widens crm.leads.read to the leads that have no assignee yet.
//
// Import lands the company's lead workbook (the leads kind) and its follow-up history (the lead_follow_ups
// kind) through the workbook importer; admin tier only, like crm.customers.import.
type crmLeadsPermissions struct{ Read, Assign, Manage, ReadTeam, ReadAll, ReadUnassigned, Import, Export string }

// crmPermissions groups the CRM bounded context surface. Slice 1 only
// ships the Leads namespace; CallLogs / Reminders / AssignmentHistory
// aggregates are gated through these four (no per-aggregate permission
// proliferation per ADR 0036 closed-set discipline).
type crmPermissions struct {
	Leads             crmLeadsPermissions
	DistributionRules crmDistributionRulesPermissions
	Customers         crmCustomersPermissions
	LeadSettings      crmLeadSettingsPermissions
	Campaigns         crmCampaignsPermissions
}

// crmCustomersPermissions: Import lands the company's customers through the workbook importer's
// customers kind (conformance design §4.3; owner decision D5). Admin tier only, like the other
// import permissions (ADR 0081); it also reads the customers kind's import log and inbox rows.
type crmCustomersPermissions struct{ Import string }

// platformUnverifiedContactsPermissions, platformMarketplacePermissions,
// cover the Platform bounded context
// surface added in ADR 0059. The Platform module ports gate on these
// strings via authn.RequirePermission / RequireAnyPermission.
type platformUnverifiedContactsPermissions struct{ Manage string }
type marketplaceLeadsPermissions struct{ Browse, Purchase string }
type marketplacePurchasesPermissions struct{ Read string }
type marketplaceWalletPermissions struct{ Read string }

// marketplacePermissions are the company-side marketplace names (tenant plane, ADR 0065 amendment):
// browse and buy leads, read purchases and the lead wallet.
type marketplacePermissions struct {
	Leads     marketplaceLeadsPermissions
	Purchases marketplacePurchasesPermissions
	Wallet    marketplaceWalletPermissions
}

// platformLeadEntitlementsPermissions lets staff set a company's free allowance; platformMarketplaceCataloguePermissions
// lets staff manage the catalogue and tiers. Both are platform-reserved.
type platformLeadEntitlementsPermissions struct{ Manage string }
type platformMarketplaceCataloguePermissions struct{ Manage string }

// crmDistributionRulesPermissions gates a company's lead distribution rules.
type crmDistributionRulesPermissions struct{ Manage string }

// crmLeadSettingsPermissions gates a company's lead settings (mature days, web form, custom fields).
type crmLeadSettingsPermissions struct{ Manage string }

// crmCampaignsPermissions gates campaigns; their routes also require crm.leads.read_all.
type crmCampaignsPermissions struct{ Manage string }

// inventoryCatalogPermissions cover Product master reads + writes
// (name, SKU, dosage form, pack size, HSN, gst_rate_bps, is_active,
// soft-delete). Per BRD §6.5 + ADR 0061 (Inventory Slice 1).
// Import (ADR 0081) lands products and batches from the workbook importer: admin tier only.
type inventoryCatalogPermissions struct{ Read, Manage, Import, Export string }

// inventoryStockPermissions cover Batch + StockMovement reads + writes.
// Manage gates POST /v1/inventory/batches + POST .../movements; Read
// gates GET .../batches + .../movements + .../products/{id}/batches.
type inventoryStockPermissions struct{ Read, Manage, Export, Approve, Block, Unblock string }

// inventoryPermissions groups the Inventory bounded context surface —
// paired Catalog (product master) + Stock (batches + movements) per
// BRD §6.5. Slice 1 ships these four; future slices (Reservation,
// LowStockAlerts) extend.
type inventoryPermissions struct {
	Catalog inventoryCatalogPermissions
	Stock   inventoryStockPermissions
}

// tasksWorkItemsPermissions cover the Tasks WorkItem aggregate per
// BRD §6.8. Every tenant member gets Read + Manage (own tasks);
// Manager-tier + OfficeAdministrator + CompanyOwner additionally get
// ReadAll (team-wide visibility via the org hierarchy) + Reassign
// (move a work item to a different membership in the manager's chain
// per §6.7 visibility rule).
//
// ReadTeam (ADR 0076) is the middle tier: the caller's own plus everyone under them in the
// reporting tree. ReadAll is the whole company.
type tasksWorkItemsPermissions struct{ Read, ReadTeam, ReadAll, Manage, Reassign, AssignOutsideTeam string }

// tasksPermissions groups the Tasks bounded context surface. Slice 1
// only ships the WorkItems namespace; future Reminders / Templates
// aggregates extend.
type tasksPermissions struct {
	WorkItems tasksWorkItemsPermissions
}

// dispatchConsignmentNotesPermissions cover the Dispatch ConsignmentNote
// aggregate per BRD §6.6. Read = view notes (operator + saga visibility);
// Manage = create slots + drive carrier status transitions (dispatched /
// in_transit / delivered / failed).
type dispatchConsignmentNotesPermissions struct{ Read, Manage string }

// dispatchPermissions groups the Dispatch bounded context surface (ADR
// 0063). Ships the ConsignmentNotes namespace.
type dispatchPermissions struct {
	ConsignmentNotes dispatchConsignmentNotesPermissions
}

// ordersQuotationsPermissions cover the Quotation aggregate (BRD §6.4):
// Read = view; Manage = create / revise / approve / reject. Which quotations
// Read shows is decided by two more permissions (ADR 0075): none = those on
// leads assigned to me; ReadTeam = mine plus my reporting hierarchy's;
// ReadAll = the whole company. Neither grants view on its own. OverrideRate =
// type a line's sale rate instead of a discount off the list rate, where the
// company allows it (pricing.rate_override; approvals design 2026-11-29); the
// discount the rate makes still counts against the member's limit.
type ordersQuotationsPermissions struct{ Read, Manage, ReadTeam, ReadAll, OverrideRate, Export string }

// ordersOrdersPermissions cover the Order aggregate: Read = view; Manage =
// drive the fulfillment lifecycle (token / confirm / pack / invoice / cancel).
// ReadTeam / ReadAll widen which orders Read shows, as for quotations (ADR 0075).
type ordersOrdersPermissions struct{ Read, Manage, Pack, ReadTeam, ReadAll, Export string }

// ordersPaymentsPermissions cover the Payment ledger: Read = view; Record =
// record a receipt.
type ordersPaymentsPermissions struct{ Read, Record, Export string }

// ordersInvoicesPermissions cover the Invoice / CreditNote read surface.
type ordersInvoicesPermissions struct{ Read, Export string }

// ordersTargetsPermissions cover sales targets: Manage = set the monthly targets of the
// members strictly inside the caller's team scope (never one's own). Reading the targets
// follows the caller's orders scope (orders.orders.read / read_team / read_all).
type ordersTargetsPermissions struct{ Manage string }

// ordersDiscountsPermissions: Approve = decide a quotation discount request above the requester's
// limit (within the decider's own limit, for a member below them).
type ordersDiscountsPermissions struct{ Approve string }

// ordersWriteOffsPermissions: Manage = post a write-off of an unpaid balance (within the caller's
// limit, else it asks); Approve = decide a write-off request, and credit a return against an opening bill.
// Approve is money, so it is in the Administrator tier's must-hold set.
type ordersWriteOffsPermissions struct{ Manage, Approve string }

// ordersCreditPermissions cover a customer's credit terms: Manage = move an invoice's due date
// and a customer's terms, limit and hold. It is conferred by role, never admin-tier-only.
// Override = confirm an order past a credit hold, with a reason.
type ordersCreditPermissions struct{ Manage, Override string }

// ordersChequesPermissions cover the cheque register: Reconcile = deposit, clear, bounce and
// settle a cheque. It is separate from payments.record so the person who collected a cheque
// does not also clear it.
type ordersChequesPermissions struct{ Reconcile string }

// ordersCustomersPermissions: Import (ADR 0081) lands customer accounts and opening bills (the
// customers' and the suppliers') from the workbook importer: admin tier only.
type ordersCustomersPermissions struct{ Import string }

// ordersPriceListsPermissions: price lists by customer class and party (PBI-60).
type ordersPriceListsPermissions struct{ Read, Write string }

// ordersSchemesPermissions: Manage creates and changes free schemes; reading them takes Quotations.Read.
type ordersSchemesPermissions struct{ Manage string }

// ordersPermissions groups the Orders bounded context surface (ADR 0063).
type ordersPermissions struct {
	Quotations ordersQuotationsPermissions
	Orders     ordersOrdersPermissions
	Payments   ordersPaymentsPermissions
	Invoices   ordersInvoicesPermissions
	Targets    ordersTargetsPermissions
	Discounts  ordersDiscountsPermissions
	WriteOffs  ordersWriteOffsPermissions
	Credit     ordersCreditPermissions
	Cheques    ordersChequesPermissions
	Customers  ordersCustomersPermissions
	Schemes    ordersSchemesPermissions
	PriceLists ordersPriceListsPermissions
}

// purchasePermissions group the Purchase bounded context surface (purchase-design.md, owner answers
// 2026-11-30). Reading goods receipts takes Orders.Read; debit notes take Bills.Manage. There is no
// purchase-order approval: placing an order needs only Orders.Manage.
//
//   - Suppliers: the supplier master (Read / Manage; Import lands suppliers from a workbook, ADR 0081).
//   - Orders: purchase orders (Read / Manage).
//   - Receipts: goods in. Manage books a receipt against an order; Direct also books one without an
//     order (held by the purchase manager).
//   - Bills: supplier bills with GST input (Read / Manage; Manage also issues debit notes).
//     AcceptVariance releases a bill held for a rate variance: the checker's step, held by managers
//     only, and never by the person who entered the bill (maker-checker, enforced by the command).
//   - Payments: supplier payments and the payables (Read / Record).
//   - Materials: packing material as stock (Read / Manage).
//   - JobWork: material sent to the job worker, its balance and the ITC-04 export (Read / Manage).
type purchasePermissions struct {
	Suppliers purchaseSuppliersPermissions
	Orders    purchaseReadManagePermissions
	Receipts  purchaseReceiptsPermissions
	Bills     purchaseBillsPermissions
	Payments  purchasePaymentsPermissions
	Materials purchaseReadManagePermissions
	JobWork   purchaseReadManagePermissions
}

// purchaseSuppliersPermissions: Read / Manage the supplier master; Import (ADR 0081) lands suppliers
// from the workbook importer: admin tier only.
type purchaseSuppliersPermissions struct{ Read, Manage, Import, Export string }

// purchaseReadManagePermissions is the Read / Manage pair most Purchase areas hold.
type purchaseReadManagePermissions struct{ Read, Manage, Export string }

// purchaseReceiptsPermissions: Manage books goods in against an order, Direct books them without one.
type purchaseReceiptsPermissions struct{ Manage, Direct string }

// purchaseBillsPermissions: Read / Manage the bills, AcceptVariance release a held one (the checker).
type purchaseBillsPermissions struct{ Read, Manage, AcceptVariance, Export string }

// purchasePaymentsPermissions: Read lists payments and payables, Record pays a supplier.
type purchasePaymentsPermissions struct{ Read, Record, Export string }

// companySettingsPermissions cover the company commerce policy (ADR 0070):
// Read = the policy, its history and the GST rate list; Manage = change the
// non-tax settings; TaxManage = change the tax, document and compliance
// settings and the GST rate list. Manage and TaxManage are held and conferred
// only at the Administrator tier or above (authority.AdminTierOnlyPermissions).
type companySettingsPermissions struct{ Read, Manage, TaxManage string }

// homeDataCompletenessPermissions: View reads what the company's data misses and what that blocks
// (GET /data-completeness, workbook importer Task 12). Implied by tenant.admin (the Company Owner, the
// Administrator and the Office Administrator); LeadKart staff read it inside a company's scope through
// the company-view platform permissions.
type homeDataCompletenessPermissions struct{ View string }

// reportsGroupPermissions: View reads a report family on screen, Export takes it out as a file. A
// list's own Export (crm.leads.export, ...) takes out what its Read shows, in the list's scope. No
// export name has a platform equivalent: a file leaves only the member's own company (ADR 0092).
type reportsGroupPermissions struct{ View, Export string }

// reportsPermissions are the report families. GST answers the whole company.
type reportsPermissions struct {
	Sales, GST, Purchase reportsGroupPermissions
	Stock, Dispatch, CRM reportsGroupPermissions
	Performance          performanceReportsPermissions
	Leaderboard, Growth  viewReportPermissions
	// Marketplace is the return on leads bought.
	Marketplace reportsGroupPermissions
}

// viewReportPermissions is a report with a screen and no file.
type viewReportPermissions struct{ View string }

// performanceReportsPermissions: View reads the caller's own activity and targets, ViewTeam also
// those of everyone under them in the reporting tree; Export takes the activity reports out as files.
type performanceReportsPermissions struct{ View, ViewTeam, Export string }

// analyticsPermissions: Manage sets the monthly activity targets of the members under the caller.
type analyticsPermissions struct{ ActivityTargets activityTargetsPermissions }

type activityTargetsPermissions struct{ Manage string }

// homePermissions groups the Home's own reads (the summary needs none: each widget carries its app's).
type homePermissions struct {
	DataCompleteness homeDataCompletenessPermissions
}

// notificationsInboxPermissions cover the recipient's own notification inbox
// (BRD §6.9): Read = list + unread-count; Manage = mark-read / dismiss /
// read-all on your OWN notifications. Both held by every tenant member — the
// inbox is self-service; recipient scoping is enforced in the query.
type notificationsInboxPermissions struct{ Read, Manage string }

// notificationsPermissions groups the Notifications bounded context surface.
type notificationsPermissions struct {
	Inbox notificationsInboxPermissions
}

// IdentityPermissions is the closed catalogue of every permission the
// system recognises. Mirror of the .NET `IdentityPermissions` static
// class. Maintain in lockstep with the intern-table list.
//
// Module-owned permission groups (Platform-context groups +
// Inventory) are declared here per ADR 0051 "single-module type
// placement" carve-out: the closed catalogue is the one place where
// every recognised permission name is enumerated, so the
// PermissionResolver + middleware see them as a single closed set
// regardless of which bounded context owns the named action.
// Adding a new module-owned permission = append to this catalogue +
// the [allNames] slice. Drift caught at test time
// (TestAll_NoDuplicates).
var IdentityPermissions = struct {
	Meta     metaPermissions
	Platform platformPermissions
	Tenants  tenantsPermissions
	Users    usersPermissions
	People   peoplePermissions
	Roles    rolesPermissions

	// CRM bounded context (ADR 0060) — CrmLead / CallLog /
	// AssignmentHistory aggregates per BRD §6.3.
	Crm crmPermissions

	// Platform bounded context (ADR 0059) — verification pipeline +
	// marketplace + lead credits.
	PlatformUnverifiedContacts   platformUnverifiedContactsPermissions
	Marketplace                  marketplacePermissions
	PlatformLeadEntitlements     platformLeadEntitlementsPermissions
	PlatformMarketplaceCatalogue platformMarketplaceCataloguePermissions

	// Inventory bounded context (ADR 0061) — Product / Batch /
	// StockMovement aggregates per BRD §6.5.
	Inventory inventoryPermissions

	// Tasks bounded context — WorkItem aggregate per BRD §6.8.
	Tasks tasksPermissions

	// Dispatch bounded context (ADR 0063) — ConsignmentNote aggregate
	// per BRD §6.6.
	Dispatch dispatchPermissions

	// Orders bounded context (ADR 0063) — Quotation / Order / Invoice /
	// CreditNote / Payment aggregates per BRD §6.4.
	Orders ordersPermissions

	// Notifications bounded context (BRD §6.9) — recipient inbox.
	Notifications notificationsPermissions

	// Company commerce settings (ADR 0070): the versioned policy, its history
	// and the GST rate list.
	CompanySettings companySettingsPermissions

	// Purchase bounded context — suppliers, purchase orders, goods in, bills, payments, packing
	// material and job work.
	Purchase purchasePermissions

	// Reports: who reads and who takes out each report family (ADR 0092).
	Reports reportsPermissions

	// Analytics: rep activity and its targets.
	Analytics analyticsPermissions

	// The Home: what the company's data misses (workbook importer Task 12).
	Home homePermissions
}{
	Meta: metaPermissions{
		TenantAdmin:                "tenant.admin",
		RequestPermissionElevation: "identity.meta.request_permission_elevation",
	},
	Platform: platformPermissions{
		TenantsView:         "platform.tenants.view",
		TenantsCreate:       "platform.tenants.create",
		TenantsManage:       "platform.tenants.manage",
		UsersView:           "platform.users.view",
		UsersCreate:         "platform.users.create",
		UsersManage:         "platform.users.manage",
		RolesView:           "platform.roles.view",
		RolesManage:         "platform.roles.manage",
		ImpersonationManage: "platform.impersonation.manage",
		TenantsOwnership:    "platform.tenants.ownership",
		AuditView:           "platform.audit.view",
	},
	Tenants: tenantsPermissions{
		View:           "identity.tenants.view",
		ViewAudit:      "identity.tenants.view_audit",
		Update:         "identity.tenants.update",
		UpdateSettings: "identity.tenants.update_settings",
		Suspend:        "identity.tenants.suspend",
		Activate:       "identity.tenants.activate",
	},
	Users: usersPermissions{
		View:              "identity.users.view",
		Create:            "identity.users.create",
		Update:            "identity.users.update",
		Deactivate:        "identity.users.deactivate",
		Reactivate:        "identity.users.reactivate",
		Unlock:            "identity.users.unlock",
		UpdatePermissions: "identity.users.update_permissions",
		Import:            "identity.users.import",
		Employment:        usersEmploymentPermissions{Manage: "identity.users.employment.manage"},
	},
	Roles: rolesPermissions{
		View:    "identity.roles.view",
		Create:  "identity.roles.create",
		Update:  "identity.roles.update",
		Manage:  "identity.roles.manage",
		Assign:  "identity.roles.assign",
		Revoke:  "identity.roles.revoke",
		Approve: "identity.roles.approve",
	},

	Crm: crmPermissions{
		Leads: crmLeadsPermissions{
			Read:     "crm.leads.read",
			Assign:   "crm.leads.assign",
			Manage:   "crm.leads.manage",
			ReadTeam: "crm.leads.read_team",
			ReadAll:  "crm.leads.read_all",

			ReadUnassigned: "crm.leads.read_unassigned",
			Import:         "crm.leads.import",
			Export:         "crm.leads.export",
		},
		Customers:         crmCustomersPermissions{Import: "crm.customers.import"},
		DistributionRules: crmDistributionRulesPermissions{Manage: "crm.distribution_rules.manage"},
		LeadSettings:      crmLeadSettingsPermissions{Manage: "crm.lead_settings.manage"},
		Campaigns:         crmCampaignsPermissions{Manage: "crm.campaigns.manage"},
	},

	PlatformUnverifiedContacts: platformUnverifiedContactsPermissions{
		Manage: "platform.unverified_contacts.manage",
	},
	Marketplace: marketplacePermissions{
		Leads:     marketplaceLeadsPermissions{Browse: "marketplace.leads.browse", Purchase: "marketplace.leads.purchase"},
		Purchases: marketplacePurchasesPermissions{Read: "marketplace.purchases.read"},
		Wallet:    marketplaceWalletPermissions{Read: "marketplace.wallet.read"},
	},
	PlatformLeadEntitlements:     platformLeadEntitlementsPermissions{Manage: "platform.lead_entitlements.manage"},
	PlatformMarketplaceCatalogue: platformMarketplaceCataloguePermissions{Manage: "platform.marketplace_catalogue.manage"},
	Inventory: inventoryPermissions{
		Catalog: inventoryCatalogPermissions{
			Read:   "inventory.catalog.read",
			Manage: "inventory.catalog.manage",
			Import: "inventory.catalog.import",
			Export: "inventory.catalog.export",
		},
		Stock: inventoryStockPermissions{
			Read:   "inventory.stock.read",
			Manage: "inventory.stock.manage",
			Export: "inventory.stock.export",
			// Approve = decide another member\'s write-off or adjustment request.
			Approve: "inventory.stock.approve",
			// Block and unblock a recalled batch.
			Block:   "inventory.stock.block",
			Unblock: "inventory.stock.unblock",
		},
	},

	Tasks: tasksPermissions{
		WorkItems: tasksWorkItemsPermissions{
			Read:     "tasks.work_items.read",
			ReadTeam: "tasks.work_items.read_team",
			ReadAll:  "tasks.work_items.read_all",
			Manage:   "tasks.work_items.manage",
			Reassign: "tasks.work_items.reassign",
			// AssignOutsideTeam = give a task to seniors and other teams (ADR 0076 W5).
			AssignOutsideTeam: "tasks.work_items.assign_outside_team",
		},
	},

	Dispatch: dispatchPermissions{
		ConsignmentNotes: dispatchConsignmentNotesPermissions{
			Read:   "dispatch.consignment_notes.read",
			Manage: "dispatch.consignment_notes.manage",
		},
	},

	Orders: ordersPermissions{
		Quotations: ordersQuotationsPermissions{
			Read:     "orders.quotations.read",
			Manage:   "orders.quotations.manage",
			ReadTeam: "orders.quotations.read_team",
			ReadAll:  "orders.quotations.read_all",
			// approvals design 2026-11-29: a typed rate, where the company allows it
			OverrideRate: "orders.quotations.override_rate",
			Export:       "orders.quotations.export",
		},
		Orders: ordersOrdersPermissions{
			Read:     "orders.orders.read",
			Manage:   "orders.orders.manage",
			Pack:     "orders.orders.pack",
			ReadTeam: "orders.orders.read_team",
			ReadAll:  "orders.orders.read_all",
			Export:   "orders.orders.export",
		},
		Payments: ordersPaymentsPermissions{
			Read:   "orders.payments.read",
			Record: "orders.payments.record",
			Export: "orders.payments.export",
		},
		Invoices: ordersInvoicesPermissions{
			Read:   "orders.invoices.read",
			Export: "orders.invoices.export",
		},
		Targets: ordersTargetsPermissions{
			Manage: "orders.targets.manage",
		},
		Discounts: ordersDiscountsPermissions{
			Approve: "orders.discounts.approve",
		},
		WriteOffs: ordersWriteOffsPermissions{
			Manage:  "orders.write_offs.manage",
			Approve: "orders.write_offs.approve",
		},
		Credit:  ordersCreditPermissions{Manage: "orders.credit.manage", Override: "orders.credit.override"},
		Cheques: ordersChequesPermissions{Reconcile: "orders.cheques.reconcile"},

		// ADR 0081: the workbook importer's customer accounts and opening bills.
		Customers:  ordersCustomersPermissions{Import: "orders.customers.import"},
		Schemes:    ordersSchemesPermissions{Manage: "orders.schemes.manage"},
		PriceLists: ordersPriceListsPermissions{Read: "orders.price_lists.read", Write: "orders.price_lists.write"},
	},

	Notifications: notificationsPermissions{
		Inbox: notificationsInboxPermissions{
			Read:   "notifications.inbox.read",
			Manage: "notifications.inbox.manage",
		},
	},

	CompanySettings: companySettingsPermissions{
		Read:      "company_settings.read",
		Manage:    "company_settings.manage",
		TaxManage: "company_settings.tax.manage",
	},

	Purchase: purchasePermissions{
		Suppliers: purchaseSuppliersPermissions{
			Read:   "purchase.suppliers.read",
			Manage: "purchase.suppliers.manage",
			Import: "purchase.suppliers.import",
			Export: "purchase.suppliers.export",
		},
		Orders: purchaseReadManagePermissions{
			Read:   "purchase.orders.read",
			Manage: "purchase.orders.manage",
			Export: "purchase.orders.export",
		},
		Receipts: purchaseReceiptsPermissions{
			Manage: "purchase.receipts.manage",
			Direct: "purchase.receipts.direct",
		},
		Bills: purchaseBillsPermissions{
			Read:           "purchase.bills.read",
			Manage:         "purchase.bills.manage",
			AcceptVariance: "purchase.bills.accept_variance",
			Export:         "purchase.bills.export",
		},
		Payments: purchasePaymentsPermissions{
			Read:   "purchase.payments.read",
			Record: "purchase.payments.record",
			Export: "purchase.payments.export",
		},
		Materials: purchaseReadManagePermissions{
			Read:   "purchase.materials.read",
			Manage: "purchase.materials.manage",
			Export: "purchase.materials.export",
		},
		JobWork: purchaseReadManagePermissions{
			Read:   "purchase.jobwork.read",
			Manage: "purchase.jobwork.manage",
			Export: "purchase.jobwork.export",
		},
	},

	Reports: reportsPermissions{
		Sales:       reportsGroupPermissions{View: "reports.sales.view", Export: "reports.sales.export"},
		GST:         reportsGroupPermissions{View: "reports.gst.view", Export: "reports.gst.export"},
		Purchase:    reportsGroupPermissions{View: "reports.purchase.view", Export: "reports.purchase.export"},
		Stock:       reportsGroupPermissions{View: "reports.stock.view", Export: "reports.stock.export"},
		Dispatch:    reportsGroupPermissions{View: "reports.dispatch.view", Export: "reports.dispatch.export"},
		CRM:         reportsGroupPermissions{View: "reports.crm.view", Export: "reports.crm.export"},
		Performance: performanceReportsPermissions{View: "reports.performance.view", ViewTeam: "reports.performance.view_team", Export: "reports.performance.export"},
		Leaderboard: viewReportPermissions{View: "reports.leaderboard.view"},
		Growth:      viewReportPermissions{View: "reports.growth.view"},
		Marketplace: reportsGroupPermissions{View: "reports.marketplace.view", Export: "reports.marketplace.export"},
	},

	Analytics: analyticsPermissions{ActivityTargets: activityTargetsPermissions{Manage: "analytics.activity_targets.manage"}},

	People: peoplePermissions{
		Attendance: peopleAttendancePermissions{
			Record: "people.attendance.record", ReadTeam: "people.attendance.read_team", ReadAll: "people.attendance.read_all",
			Manage: "people.attendance.manage", ManageAll: "people.attendance.manage_all", Export: "people.attendance.export",
		},
		Leave: peopleLeavePermissions{
			Apply: "people.leave.apply", ReadTeam: "people.leave.read_team", ReadAll: "people.leave.read_all",
			Approve: "people.leave.approve", ApproveAll: "people.leave.approve_all", Export: "people.leave.export",
		},
		Reports: peopleReportsPermissions{
			Submit: "people.reports.submit", ReadTeam: "people.reports.read_team", ReadAll: "people.reports.read_all",
			Review: "people.reports.review", Export: "people.reports.export",
		},
		Reviews:   peopleReviewsPermissions{ReadTeam: "people.reviews.read_team", ReadAll: "people.reviews.read_all", Write: "people.reviews.write"},
		Configure: "people.configure",
	},

	Home: homePermissions{DataCompleteness: homeDataCompletenessPermissions{View: "home.data_completeness.view"}},
}

func allNames() []string {
	p := IdentityPermissions
	return []string{
		p.Meta.TenantAdmin, p.Meta.RequestPermissionElevation,
		p.Platform.TenantsView, p.Platform.TenantsCreate, p.Platform.TenantsManage,
		p.Platform.UsersView, p.Platform.UsersCreate, p.Platform.UsersManage,
		p.Platform.RolesView, p.Platform.RolesManage, p.Platform.ImpersonationManage, p.Platform.TenantsOwnership,
		p.Platform.AuditView,
		p.Tenants.View, p.Tenants.ViewAudit, p.Tenants.Update, p.Tenants.UpdateSettings,
		p.Tenants.Suspend, p.Tenants.Activate,
		p.Users.View, p.Users.Create, p.Users.Update,
		p.Users.Deactivate, p.Users.Reactivate, p.Users.Unlock,
		p.Users.UpdatePermissions, p.Users.Import, p.Users.Employment.Manage,

		// People module (roadmap P-1 to P-4).
		p.People.Attendance.Record, p.People.Attendance.ReadTeam, p.People.Attendance.ReadAll,
		p.People.Attendance.Manage, p.People.Attendance.ManageAll, p.People.Attendance.Export,
		p.People.Leave.Apply, p.People.Leave.ReadTeam, p.People.Leave.ReadAll,
		p.People.Leave.Approve, p.People.Leave.ApproveAll, p.People.Leave.Export,
		p.People.Reports.Submit, p.People.Reports.ReadTeam, p.People.Reports.ReadAll, p.People.Reports.Review, p.People.Reports.Export,
		p.People.Reviews.ReadTeam, p.People.Reviews.ReadAll, p.People.Reviews.Write, p.People.Configure,
		p.Roles.View, p.Roles.Create, p.Roles.Update, p.Roles.Manage,
		p.Roles.Assign, p.Roles.Revoke, p.Roles.Approve,

		// CRM bounded context (ADR 0060).
		p.Crm.Leads.Read, p.Crm.Leads.Assign, p.Crm.Leads.Manage, p.Crm.Leads.ReadTeam, p.Crm.Leads.ReadAll, p.Crm.Leads.ReadUnassigned, p.Crm.Leads.Import, p.Crm.Leads.Export,
		p.Crm.Customers.Import, p.Crm.DistributionRules.Manage, p.Crm.LeadSettings.Manage, p.Crm.Campaigns.Manage,

		// Platform bounded context (ADR 0059).
		p.PlatformUnverifiedContacts.Manage,
		p.Marketplace.Leads.Browse, p.Marketplace.Leads.Purchase, p.Marketplace.Purchases.Read, p.Marketplace.Wallet.Read,
		p.PlatformLeadEntitlements.Manage, p.PlatformMarketplaceCatalogue.Manage,

		// Inventory bounded context (ADR 0061).
		p.Inventory.Catalog.Read, p.Inventory.Catalog.Manage, p.Inventory.Catalog.Import, p.Inventory.Catalog.Export,
		p.Inventory.Stock.Read, p.Inventory.Stock.Manage, p.Inventory.Stock.Export, p.Inventory.Stock.Approve, p.Inventory.Stock.Block, p.Inventory.Stock.Unblock,

		// Tasks bounded context (BRD §6.8).
		p.Tasks.WorkItems.Read, p.Tasks.WorkItems.ReadTeam, p.Tasks.WorkItems.ReadAll,
		p.Tasks.WorkItems.Manage, p.Tasks.WorkItems.Reassign, p.Tasks.WorkItems.AssignOutsideTeam,

		// Dispatch bounded context (ADR 0063).
		p.Dispatch.ConsignmentNotes.Read, p.Dispatch.ConsignmentNotes.Manage,

		// Orders bounded context (ADR 0063).
		p.Orders.Quotations.Read, p.Orders.Quotations.Manage,
		p.Orders.Quotations.ReadTeam, p.Orders.Quotations.ReadAll, p.Orders.Quotations.OverrideRate,
		p.Orders.Orders.Read, p.Orders.Orders.Manage, p.Orders.Orders.Pack,
		p.Orders.Orders.ReadTeam, p.Orders.Orders.ReadAll,
		p.Orders.Payments.Read, p.Orders.Payments.Record,
		p.Orders.Invoices.Read,
		p.Orders.Targets.Manage,
		p.Orders.Schemes.Manage,
		p.Orders.PriceLists.Read, p.Orders.PriceLists.Write,
		p.Orders.Discounts.Approve,
		p.Orders.WriteOffs.Manage, p.Orders.WriteOffs.Approve,
		p.Orders.Credit.Manage, p.Orders.Credit.Override, p.Orders.Cheques.Reconcile,
		p.Orders.Customers.Import,

		// Notifications bounded context (BRD §6.9).
		p.Notifications.Inbox.Read, p.Notifications.Inbox.Manage,

		// Company commerce settings (ADR 0070).
		p.CompanySettings.Read, p.CompanySettings.Manage, p.CompanySettings.TaxManage,

		// Purchase bounded context.
		p.Purchase.Suppliers.Read, p.Purchase.Suppliers.Manage, p.Purchase.Suppliers.Import,
		p.Purchase.Orders.Read, p.Purchase.Orders.Manage,
		p.Purchase.Receipts.Manage, p.Purchase.Receipts.Direct,
		p.Purchase.Bills.Read, p.Purchase.Bills.Manage, p.Purchase.Bills.AcceptVariance,
		p.Purchase.Payments.Read, p.Purchase.Payments.Record,
		p.Purchase.Materials.Read, p.Purchase.Materials.Manage,
		p.Purchase.JobWork.Read, p.Purchase.JobWork.Manage,

		// Reports and list export (ADR 0092).
		p.Reports.Sales.View, p.Reports.Sales.Export, p.Reports.GST.View, p.Reports.GST.Export,
		p.Reports.Purchase.View, p.Reports.Purchase.Export,
		p.Reports.Stock.View, p.Reports.Stock.Export, p.Reports.Dispatch.View, p.Reports.Dispatch.Export,
		p.Reports.CRM.View, p.Reports.CRM.Export,
		p.Reports.Performance.View, p.Reports.Performance.ViewTeam, p.Reports.Performance.Export, p.Analytics.ActivityTargets.Manage,
		p.Reports.Leaderboard.View, p.Reports.Growth.View, p.Reports.Marketplace.View, p.Reports.Marketplace.Export,
		p.Orders.Quotations.Export, p.Orders.Orders.Export, p.Orders.Payments.Export, p.Orders.Invoices.Export,
		p.Purchase.Suppliers.Export, p.Purchase.Orders.Export, p.Purchase.Bills.Export, p.Purchase.Payments.Export,
		p.Purchase.Materials.Export, p.Purchase.JobWork.Export,

		// The Home (workbook importer Task 12).
		p.Home.DataCompleteness.View,
	}
}

// intern is the closed catalogue's flyweight table, built once at package load from the constant
// name list and never written afterwards (read-only, so safe for concurrent use without a lock).
var intern = func() map[string]*Permission {
	names := allNames()
	m := make(map[string]*Permission, len(names))
	for _, n := range names {
		m[n] = &Permission{name: n}
	}
	return m
}()

// All returns every catalogue entry as an interned [Permission] slice.
func All() []*Permission {
	names := allNames()
	out := make([]*Permission, len(names))
	for i, n := range names {
		out[i] = intern[n]
	}
	return out
}

// FromConstant returns the interned [Permission] for a known catalogue
// constant. Panics on miss — callers MUST pass an `IdentityPermissions.X`
// reference. Use [TryFromConstant] for untrusted input.
func FromConstant(name string) *Permission {
	p, ok := intern[name]
	if !ok {
		panic(fmt.Sprintf("permission: %q not in catalogue", name))
	}
	return p
}

// TryFromConstant is the Result-shaped lookup for untrusted input.
func TryFromConstant(name string) (*Permission, error) {
	if strings.TrimSpace(name) == "" {
		return nil, ErrEmpty
	}
	if p, ok := intern[strings.TrimSpace(name)]; ok {
		return p, nil
	}
	return nil, fmt.Errorf("%w: %q", ErrUnknown, name)
}

// Create is the open-input validator (charset + length bounds). Returns
// the interned pointer when input matches a catalogue entry; fresh
// non-interned otherwise.
func Create(name string) (*Permission, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil, ErrEmpty
	}
	if len(trimmed) < NameMinLength || len(trimmed) > NameMaxLength {
		return nil, fmt.Errorf("%w: length %d not in [%d,%d]",
			ErrFormat, len(trimmed), NameMinLength, NameMaxLength)
	}
	for _, r := range trimmed {
		ok := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == ':'
		if !ok {
			return nil, fmt.Errorf("%w: invalid char %q", ErrFormat, r)
		}
	}
	if p, ok := intern[trimmed]; ok {
		return p, nil
	}
	return &Permission{name: trimmed}, nil
}

// IsKnown reports whether the supplied name appears in the closed catalogue.
func IsKnown(name string) bool {
	_, ok := intern[name]
	return ok
}
