// reads_wiring.go — the builders of the query-backed bridges: each constructs the owner module's read
// adapter and query handler once, over the transactor's pool, and hands back the bridge that converts it
// to the consumer's port. The two binaries and the wired http tests build them here and nowhere else.
package bridges

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	importsadapters "github.com/leadkart/leadkart-go/internal/imports/adapters"
	importsquery "github.com/leadkart/leadkart-go/internal/imports/app/query"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformquery "github.com/leadkart/leadkart-go/internal/platform/app/query"
)

// NewApprovers binds the nearest approver: Orders' handler over Identity's holders and reporting tree
// and Orders' policy replica.
func NewApprovers(tx *pg.Transactor, tree *identityadapters.ReportingTreePG) Approvers {
	pool := tx.Pool()
	return Approvers{Nearest: ordersquery.NewNearestApproverHandler(
		ApproverHolders{Query: identityquery.NewRankedHoldersHandler(identityadapters.NewPermissionHolderReader(pool, tx))},
		ApproverAncestors{Query: identityquery.NewAncestorsHandler(tree)},
		ordersadapters.NewPolicyReplicaRepository(pool, tx))}
}

// NewCompanyGaps binds the Home's company profile gaps to Identity's tenant.
func NewCompanyGaps(tx *pg.Transactor) CompanyGaps {
	return CompanyGaps{Query: identityquery.NewCompanyGapsHandler(
		identityadapters.NewTenantRepository(tx.Pool(), tx), identityadapters.NewCompanyLicenceRepository(tx), time.Now)}
}

// NewCompanyName binds the Home's company name to Identity's tenant.
func NewCompanyName(tx *pg.Transactor) CompanyName {
	return CompanyName{Query: identityquery.NewCompanyNameHandler(identityadapters.NewTenantRepository(tx.Pool(), tx))}
}

// NewEmailChangeApprovers binds the email-change approvers to Identity's holders and tenant.
func NewEmailChangeApprovers(tx *pg.Transactor) EmailChangeApprovers {
	pool := tx.Pool()
	facts := identityadapters.NewEmailChangeApproverFacts(identityadapters.NewPermissionHolderReader(pool, tx), identityadapters.NewTenantRepository(pool, tx))
	return EmailChangeApprovers{Query: identityquery.NewEmailChangeApproversHandler(facts)}
}

// NewSignedInElsewhere binds the sign-in-elsewhere notice to Identity's members, persons and holders.
func NewSignedInElsewhere(tx *pg.Transactor) SignedInElsewhere {
	pool := tx.Pool()
	facts := identityadapters.NewSignedInElsewhereFacts(identityadapters.NewPermissionHolderReader(pool, tx),
		identityadapters.NewMembershipRepository(pool, tx), identityadapters.NewPersonRepository(pool, tx))
	return SignedInElsewhere{Query: identityquery.NewSignedInElsewhereRecipientsHandler(facts)}
}

// NewMemberNames binds Orders' member names to Identity's name resolution.
func NewMemberNames(tx *pg.Transactor) MemberNames {
	return MemberNames{Query: identityquery.NewResolveMemberNamesHandler(identityadapters.NewMemberNamesPG(tx.Pool(), tx))}
}

// NewTaskMembers binds Tasks' membership probe to Identity's current-member probe over the shared tree.
func NewTaskMembers(tree *identityadapters.ReportingTreePG) TaskMembers {
	return TaskMembers{Query: identityquery.NewIsCurrentMemberHandler(tree), Tree: tree}
}

func activeHolders(tx *pg.Transactor) identityquery.ActiveHoldersOfHandler {
	return identityquery.NewActiveHoldersOfHandler(identityadapters.NewPermissionHolderReader(tx.Pool(), tx))
}

// NewStockAlertRecipients binds the stock alert addressees to Identity's holders.
func NewStockAlertRecipients(tx *pg.Transactor) StockAlertRecipients {
	return StockAlertRecipients{Holders: activeHolders(tx)}
}

// NewReceivableAlertRecipients binds the receivable alert addressees to Identity's holders and CRM's lead owner.
func NewReceivableAlertRecipients(tx *pg.Transactor) ReceivableAlertRecipients {
	return ReceivableAlertRecipients{Holders: activeHolders(tx), Leads: NewLeadOwner(tx)}
}

// NewPurchaseAlertRecipients binds the purchase alert addressees to Identity's holders.
func NewPurchaseAlertRecipients(tx *pg.Transactor) PurchaseAlertRecipients {
	return PurchaseAlertRecipients{Holders: activeHolders(tx)}
}

// NewPeopleApprovers binds who is told of a request with no manager to Identity's ranked holders.
func NewPeopleApprovers(tx *pg.Transactor) PeopleApprovers {
	pool := tx.Pool()
	return PeopleApprovers{
		Holders: identityquery.NewRankedHoldersHandler(identityadapters.NewPermissionHolderReader(pool, tx)),
		People:  identityquery.NewTargetPeopleHandler(identityadapters.NewMemberRolesPG(pool, tx)),
	}
}

// NewLeadOwner binds the lead owner question to CRM's lead reads.
func NewLeadOwner(tx *pg.Transactor) LeadOwner {
	return LeadOwner{Query: crmquery.NewLeadOwnerHandler(crmadapters.NewLeadReads(tx.Pool(), tx))}
}

// NewLeadAssignments binds the lead scope's LeadSource to CRM's lead reads.
func NewLeadAssignments(tx *pg.Transactor) LeadAssignments {
	return LeadAssignments{Query: crmquery.NewLeadAssignmentsHandler(crmadapters.NewLeadReads(tx.Pool(), tx))}
}

// NewOrderLeads binds Dispatch's order lead resolver to Orders' lead-of-order read.
func NewOrderLeads(tx *pg.Transactor) OrderLeads {
	return OrderLeads{Query: ordersquery.NewLeadOfOrderHandler(ordersadapters.NewOrderLeadReader(tx.Pool(), tx))}
}

// NewSupplyStates binds a sale's parties to Identity's company and CRM's lead.
func NewSupplyStates(tx *pg.Transactor) SupplyStates {
	pool := tx.Pool()
	return SupplyStates{
		Company: identityquery.NewCompanyGSTHandler(identityadapters.NewTenantRepository(pool, tx)),
		Leads:   crmquery.NewLeadPartyHandler(crmadapters.NewLeadReads(pool, tx)),
	}
}

// NewTargetPeople binds the sales targets' members to Identity's people, holders and CRM's lead owners.
func NewTargetPeople(tx *pg.Transactor) TargetPeople {
	pool := tx.Pool()
	return TargetPeople{
		People:  identityquery.NewTargetPeopleHandler(identityadapters.NewMemberRolesPG(pool, tx)),
		Holders: activeHolders(tx),
		Owners:  crmquery.NewLeadOwnersAmongHandler(crmadapters.NewLeadOwners(pool, tx)),
	}
}

// NewActivityMembers binds the activity targets' members to Identity's people.
func NewActivityMembers(tx *pg.Transactor) ActivityMembers {
	return ActivityMembers{People: identityquery.NewTargetPeopleHandler(identityadapters.NewMemberRolesPG(tx.Pool(), tx))}
}

// NewTargetProducts binds the sales targets' products to Inventory's names.
func NewTargetProducts(tx *pg.Transactor) TargetProducts {
	return TargetProducts{Query: inventoryquery.NewProductNamesHandler(inventoryadapters.NewProductFactsReader(tx.Pool(), tx))}
}

// NewHomeTargets binds the Home's "targets to set" count over Orders' reader and the targets' people.
func NewHomeTargets(tx *pg.Transactor) HomeTargets {
	return HomeTargets{Count: ordersquery.NewCountTargetsToSetHandler(ordersadapters.NewTargetReader(tx.Pool(), tx), NewTargetPeople(tx))}
}

// NewPurchaseProducts binds Purchase's catalogue question to Inventory's product facts.
func NewPurchaseProducts(tx *pg.Transactor) PurchaseProducts {
	return PurchaseProducts{Query: inventoryquery.NewProductFactsHandler(inventoryadapters.NewProductFactsReader(tx.Pool(), tx))}
}

// NewPurchaseLowStock binds Purchase's reorder suggestions to Inventory's low-stock read.
func NewPurchaseLowStock(tx *pg.Transactor) PurchaseLowStock {
	return PurchaseLowStock{Query: inventoryquery.NewProductsBelowReorderHandler(inventoryadapters.NewHomeFacts(tx.Pool(), tx))}
}

// NewPurchaseReceiptJudge binds Purchase's receipt judgement to Inventory's rule over its product and batch facts and the
// company's policy replica.
func NewPurchaseReceiptJudge(tx *pg.Transactor, now func() time.Time) PurchaseReceiptJudge {
	pool := tx.Pool()
	facts := inventoryadapters.NewReceiptFactsReader(tx, inventoryadapters.NewProductRepository(pool, tx), inventoryadapters.NewBatchRepository(pool, tx))
	return PurchaseReceiptJudge{Query: inventoryquery.NewJudgeReceiptHandler(facts, inventoryadapters.NewPolicyReplicaRepository(pool, tx), now)}
}

// NewPurchaseQuarantine binds Purchase's batch questions to Inventory's reads.
func NewPurchaseQuarantine(tx *pg.Transactor, now func() time.Time) PurchaseQuarantine {
	pool := tx.Pool()
	return PurchaseQuarantine{
		Query:   inventoryquery.NewGetBatchHandler(inventoryadapters.NewBatchRepository(pool, tx), inventoryadapters.NewPolicyReplicaRepository(pool, tx), now),
		Sources: inventoryquery.NewRebatchSourcesHandler(inventoryadapters.NewStockChangeReader(pool, tx)),
	}
}

// NewPurchaseCompany binds Purchase's company GST question to Identity's company record.
func NewPurchaseCompany(tx *pg.Transactor) PurchaseCompany {
	return PurchaseCompany{Query: identityquery.NewCompanyGSTHandler(identityadapters.NewTenantRepository(tx.Pool(), tx))}
}

// NewCustomerKeys binds Orders' customer key read to CRM's customers by key.
func NewCustomerKeys(tx *pg.Transactor) CustomerKeys {
	return CustomerKeys{Query: crmquery.NewCustomersByKeyHandler(crmadapters.NewLeadReads(tx.Pool(), tx))}
}

// NewHeldRows binds every kind's held-row reader to the imports module's inbox.
func NewHeldRows(tx *pg.Transactor) HeldRows {
	return HeldRows{Query: importsquery.NewGetHeldRowHandler(importsadapters.NewInboxRepository(tx.Pool(), tx))}
}

// NewScheduleUsage binds the company settings' schedule usage question to Inventory's query.
func NewScheduleUsage(tx *pg.Transactor) ScheduleUsage {
	return ScheduleUsage{Query: inventoryquery.NewScheduleUsageHandler(inventoryadapters.NewScheduleUsageReader(tx.Pool(), tx))}
}

// NewNumberSeries binds the company settings' number-series question to Orders' query.
func NewNumberSeries(tx *pg.Transactor, now func() time.Time) NumberSeries {
	pool := tx.Pool()
	return NumberSeries{Query: ordersquery.NewNumberSeriesHandler(
		ordersadapters.NewNumberSeriesReader(pool, tx), ordersadapters.NewPolicyReplicaRepository(pool, tx), now)}
}

// NewOwnerDirectory binds CRM's owner match of imported customers to Identity's members and persons.
func NewOwnerDirectory(tx *pg.Transactor) OwnerDirectory {
	pool := tx.Pool()
	members := identityadapters.NewMembershipRepository(pool, tx)
	return OwnerDirectory{
		ByKeys:  identityquery.NewCurrentMembersByOwnerKeysHandler(members),
		KeysOf:  identityquery.NewOwnerKeysOfMembersHandler(members, identityadapters.NewPersonRepository(pool, tx)),
		Persons: identityquery.NewCurrentMembershipsOfPersonHandler(members),
	}
}

// NewLeadAccountCompany binds the platform's lead account to Identity's company name and slug.
func NewLeadAccountCompany(tx *pg.Transactor) LeadAccountCompany {
	return LeadAccountCompany{Query: identityquery.NewCompanyIdentityHandler(identityadapters.NewTenantRepository(tx.Pool(), tx))}
}

// NewActiveMembers binds Notifications' "can this person be told" to Identity's member status.
func NewActiveMembers(tx *pg.Transactor) ActiveMembers {
	return ActiveMembers{Query: identityquery.NewIsActiveMemberHandler(identityadapters.NewMemberStatuses(identityadapters.NewMembershipRepository(tx.Pool(), tx), identityadapters.NewPersonRepository(tx.Pool(), tx)))}
}

// NewLeadConvertedRecipients binds the conversion notice's addressees to CRM's lead owner and the reporting tree.
func NewLeadConvertedRecipients(tx *pg.Transactor, tree *identityadapters.ReportingTreePG) LeadConvertedRecipients {
	return LeadConvertedRecipients{Owners: NewLeadOwner(tx), Managers: tree, Active: NewActiveMembers(tx)}
}

// NewReorderRecipients binds the reorder follow-up's addressees to CRM's lead owner, the reporting tree and the
// lead distributors.
func NewReorderRecipients(tx *pg.Transactor, tree *identityadapters.ReportingTreePG) ReorderRecipients {
	return ReorderRecipients{Owners: NewLeadOwner(tx), Managers: tree, Distributors: NewCompanyAlertRecipients(tx)}
}

// NewMarketplaceAlertRecipients binds the lead allowance alert addressees to Identity's holders.
func NewMarketplaceAlertRecipients(tx *pg.Transactor) MarketplaceAlertRecipients {
	return MarketplaceAlertRecipients{Holders: activeHolders(tx)}
}

// NewCompanyAlertRecipients binds the new-lead and drug-licence addressees to Identity's holders.
func NewCompanyAlertRecipients(tx *pg.Transactor) CompanyAlertRecipients {
	return CompanyAlertRecipients{Holders: activeHolders(tx)}
}

// NewSavedSearchAlertMatches binds the saved-search alert to Identity's views and holders and Platform's browse.
func NewSavedSearchAlertMatches(tx *pg.Transactor, parse BrowseFilterParser) SavedSearchMatches {
	return NewSavedSearchMatches(
		identityquery.NewAlertingViewsHandler(identityadapters.NewSavedViewRepository(tx)),
		activeHolders(tx),
		platformquery.NewBrowseMarketplaceHandler(platformadapters.NewBrowseReader(tx.Pool(), tx), time.Now),
		parse,
	)
}

// NewInvoiceParties binds what an invoice freezes about its parties to the modules that record them.
func NewInvoiceParties(tx *pg.Transactor) InvoiceParties {
	pool := tx.Pool()
	return InvoiceParties{
		Company:  identityquery.NewCompanyProfileHandler(identityadapters.NewTenantRepository(pool, tx)),
		Licences: identityquery.NewValidLicencesHandler(identityadapters.NewCompanyLicenceRepository(tx)),
		Settings: companysettingsquery.NewPrintSettingsHandler(
			companysettingsadapters.NewDocumentSettingsRepository(pool, tx), companysettingsadapters.NewBankAccountRepository(pool, tx)),
		Leads: crmquery.NewLeadPartyHandler(crmadapters.NewLeadReads(pool, tx)),
	}
}

// NewPurchaseSeller binds what a purchase document freezes about the company.
func NewPurchaseSeller(tx *pg.Transactor) PurchaseSeller {
	return PurchaseSeller{Parties: NewInvoiceParties(tx)}
}
