// wire_platform.go — the composition root of the Platform module (ADR 0059).

package host

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/host/bridges"

	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformquery "github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
)

// ----- Platform wiring (ADR 0059 — Slice 1) -------------------------------

// WirePlatform wires the Platform module per ADR 0059. Reuses the
// same pgxpool + transactor as Identity (single DB, schema-per-module
// per ADR 0001). Returns an Application + the concrete repository
// pointers — main()'s newServer threads the Application into the HTTP
// handler tree.
func WirePlatform(deps Deps) platformapp.Application {
	pool, tx, now := deps.Pool, deps.Tx, deps.Now

	contacts := platformadapters.NewUnverifiedContactRepository(pool, tx)
	mobiles := platformadapters.NewMobileRegistry(pool)
	calls := platformadapters.NewVerificationCallRepository(pool, tx)
	leads := platformadapters.NewPlatformLeadRepository(pool, tx)
	accounts := platformadapters.NewLeadAccountRepository(pool, tx)
	tiers := platformadapters.NewLeadTierReader(pool)
	accountReader := platformadapters.NewLeadAccountReader(pool, tx)
	contactReader := platformadapters.NewUnverifiedContactReader(pool, tx)
	outboxEnq := platformadapters.NewOutboxEnqueuer()

	// Platform aggregate-ID factories (Pure Domain refactor — see
	// buildIdentityApp for the canon).
	newContactID := func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }
	newCallID := func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }
	newLeadID := func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }
	newPurchaseID := func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) }
	uploads := platformadapters.NewContactUploadRepository(pool, tx)
	uploadReader := platformadapters.NewContactUploadReader(pool, tx)
	purchases := platformadapters.NewPurchaseReader(pool, tx)
	browse := platformadapters.NewBrowseReader(pool, tx)
	catalogue := platformadapters.NewCatalogueReader(pool, tx)

	tree := NewProductionHierarchyReader(tx)

	requestPurchase := platformcommand.NewRequestPurchaseHandler(leads, now, newPurchaseID)
	getAccount := platformquery.NewGetLeadAccountHandler(accounts, now)
	return platformapp.Application{
		// the buyer's reach judges who a purchase may be assigned to (ADR 0076 W5), as the CRM's own assign does
		LeadTeam: tree,
		Members:  tree,
		Commands: platformapp.Commands{
			CreateUnverifiedContact: platformcommand.NewCreateUnverifiedContactHandler(tx, contacts, mobiles, now, newContactID),
			LogVerificationCall:     platformcommand.NewLogVerificationCallHandler(tx, calls, contacts, now, newCallID),
			VerifyUnverifiedContact: platformcommand.NewVerifyUnverifiedContactHandler(tx, contacts, platformadapters.NewVerificationCallRepository(pool, tx), tiers, outboxEnq, now, newLeadID),
			RejectUnverifiedContact: platformcommand.NewRejectUnverifiedContactHandler(contacts, now),
			EditUnverifiedContact:   platformcommand.NewEditUnverifiedContactHandler(tx, contacts, mobiles, now),
			SetDoNotContact:         platformcommand.NewSetDoNotContactHandler(tx, contacts, platformadapters.NewDoNotContactRepository(pool, tx), now),
			RequestPurchase:         requestPurchase,
			Checkout:                platformcommand.NewCheckoutHandler(requestPurchase, platformadapters.NewAccountCapacity(getAccount, pool, tx)),
			RetryPurchase:           platformcommand.NewRetryPurchaseHandler(tx, leads, outboxEnq, now),
			ChargeAccount:           platformcommand.NewChargeAccountHandler(tx, accounts, outboxEnq, now),
			ConfirmPurchase:         platformcommand.NewConfirmPurchaseHandler(tx, leads, outboxEnq, now),
			FailPurchase:            platformcommand.NewFailPurchaseHandler(leads, now),
			SetEntitlement:          platformcommand.NewSetEntitlementHandler(accounts, bridges.NewLeadAccountCompany(tx), now),
			ImportContacts:          platformcommand.NewImportContactsHandler(tx, contacts, uploads, mobiles, now, newContactID),
			ApproveUpload:           platformcommand.NewApproveUploadHandler(tx, uploads, outboxEnq, now),
			EditListing:             platformcommand.NewEditListingHandler(leads, tiers, now),
			UnlistLead:              platformcommand.NewUnlistLeadHandler(leads, now),
			RelistLead:              platformcommand.NewRelistLeadHandler(tx, contacts, mobiles, leads, now),
			ReverifyContact:         platformcommand.NewReverifyContactHandler(tx, leads, contacts, platformadapters.NewVerificationCallRepository(pool, tx), outboxEnq, now, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }),
			SetTier:                 platformcommand.NewSetTierHandler(catalogue, now),
			SetDiscountRule:         platformcommand.NewSetDiscountRuleHandler(catalogue, now),
		},
		Queries: platformapp.Queries{
			ListUnverifiedContacts: platformquery.NewListUnverifiedContactsHandler(contactReader, now),
			GetContactDetail:       platformquery.NewGetContactDetailHandler(contactReader),
			ListContactCalls:       platformquery.NewListContactCallsHandler(contactReader),
			BrowseMarketplace:      platformquery.NewBrowseMarketplaceHandler(browse, now),
			GetMarketplaceLead:     platformquery.NewGetMarketplaceLeadHandler(browse),
			LeadVisible:            platformquery.NewLeadVisibleHandler(browse),
			GetLeadAccount:         getAccount,
			ListEntitlements:       platformquery.NewListEntitlementsHandler(accountReader, now),
			GetEntitlement:         platformquery.NewGetEntitlementHandler(accounts, now),
			GetPurchase:            platformquery.NewGetPurchaseHandler(purchases, now),
			ListPurchases:          platformquery.NewListPurchasesHandler(purchases, now),
			ListWalletEntries:      platformquery.NewListWalletEntriesHandler(platformadapters.NewWalletEntryReader(pool, tx)),
			ListUploads:            platformquery.NewListUploadsHandler(uploadReader),
			GetUpload:              platformquery.NewGetUploadHandler(uploadReader),
			ListCatalogue:          platformquery.NewListCatalogueHandler(catalogue),
			GetCatalogueLead:       platformquery.NewGetCatalogueLeadHandler(catalogue),
			GetTiers:               platformquery.NewGetTiersHandler(catalogue),
			GetDiscountRule:        platformquery.NewGetDiscountRuleHandler(catalogue),
		},
	}
}
