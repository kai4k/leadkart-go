// Package service builds the Platform module: what the hosts run and what the component tests
// drive (ADR 0062). The host passes the neighbours' bridges, a test passes fakes.
package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/domain/verificationcall"
)

// Tree is the reporting tree a purchase's assignee is judged in.
type Tree interface {
	app.TeamReader
	app.CurrentMemberChecker
}

// Neighbours is what Platform asks of the other modules.
type Neighbours struct {
	Tree      Tree
	Companies command.CompanyNamer
}

// NewApplication wires the Platform application over one pool and its transactor.
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time, n Neighbours) app.Application {
	contacts := adapters.NewUnverifiedContactRepository(pool, tx)
	mobiles := adapters.NewMobileRegistry(pool)
	calls := adapters.NewVerificationCallRepository(pool, tx)
	leads := adapters.NewPlatformLeadRepository(pool, tx)
	accounts := adapters.NewLeadAccountRepository(pool, tx)
	tiers := adapters.NewLeadTierReader(pool)
	accountReader := adapters.NewLeadAccountReader(pool, tx)
	contactReader := adapters.NewUnverifiedContactReader(pool, tx)
	outboxEnq := adapters.NewOutboxEnqueuer()

	// Platform aggregate-ID factories (Pure Domain refactor — see
	// buildIdentityApp for the canon).
	newContactID := func() unverifiedcontact.ID { return unverifiedcontact.ID(ids.NewV7().String()) }
	newCallID := func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }
	newLeadID := func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }
	newPurchaseID := func() platformlead.PurchaseID { return platformlead.PurchaseID(ids.NewV7().String()) }
	uploads := adapters.NewContactUploadRepository(pool, tx)
	uploadReader := adapters.NewContactUploadReader(pool, tx)
	purchases := adapters.NewPurchaseReader(pool, tx)
	browse := adapters.NewBrowseReader(pool, tx)
	catalogue := adapters.NewCatalogueReader(pool, tx)

	requestPurchase := command.NewRequestPurchaseHandler(leads, adapters.NewCustomerPhones(pool, tx), now, newPurchaseID)
	getAccount := query.NewGetLeadAccountHandler(accounts, now)
	return app.Application{
		// the buyer's reach judges who a purchase may be assigned to (ADR 0076 W5), as the CRM's own assign does
		LeadTeam: n.Tree,
		Members:  n.Tree,
		Commands: app.Commands{
			CreateUnverifiedContact: command.NewCreateUnverifiedContactHandler(tx, contacts, mobiles, now, newContactID),
			LogVerificationCall:     command.NewLogVerificationCallHandler(tx, calls, contacts, now, newCallID),
			VerifyUnverifiedContact: command.NewVerifyUnverifiedContactHandler(tx, contacts, adapters.NewVerificationCallRepository(pool, tx), tiers, outboxEnq, now, newLeadID),
			RejectUnverifiedContact: command.NewRejectUnverifiedContactHandler(contacts, now),
			EditUnverifiedContact:   command.NewEditUnverifiedContactHandler(tx, contacts, mobiles, now),
			SetDoNotContact:         command.NewSetDoNotContactHandler(tx, contacts, adapters.NewDoNotContactRepository(pool, tx), now),
			RequestPurchase:         requestPurchase,
			Checkout:                command.NewCheckoutHandler(requestPurchase, adapters.NewAccountCapacity(getAccount, pool, tx)),
			RetryPurchase:           command.NewRetryPurchaseHandler(tx, leads, outboxEnq, now),
			ChargeAccount:           command.NewChargeAccountHandler(tx, accounts, outboxEnq, now),
			ConfirmPurchase:         command.NewConfirmPurchaseHandler(tx, leads, outboxEnq, now),
			FailPurchase:            command.NewFailPurchaseHandler(leads, now),
			SetEntitlement:          command.NewSetEntitlementHandler(accounts, n.Companies, now),
			ImportContacts:          command.NewImportContactsHandler(tx, contacts, uploads, mobiles, now, newContactID),
			ApproveUpload:           command.NewApproveUploadHandler(tx, uploads, tiers, outboxEnq, now),
			EditListing:             command.NewEditListingHandler(leads, tiers, now),
			UnlistLead:              command.NewUnlistLeadHandler(leads, now),
			RelistLead:              command.NewRelistLeadHandler(tx, contacts, mobiles, leads, now),
			ReverifyContact:         command.NewReverifyContactHandler(tx, leads, contacts, adapters.NewVerificationCallRepository(pool, tx), outboxEnq, now, func() verificationcall.ID { return verificationcall.ID(ids.NewV7().String()) }),
			SetTier:                 command.NewSetTierHandler(catalogue, now),
			SetDiscountRule:         command.NewSetDiscountRuleHandler(catalogue, now),
		},
		Queries: app.Queries{
			ListUnverifiedContacts: query.NewListUnverifiedContactsHandler(contactReader, now),
			GetContactDetail:       query.NewGetContactDetailHandler(contactReader),
			ListContactCalls:       query.NewListContactCallsHandler(contactReader),
			BrowseMarketplace:      query.NewBrowseMarketplaceHandler(browse, now),
			GetMarketplaceLead:     query.NewGetMarketplaceLeadHandler(browse),
			LeadVisible:            query.NewLeadVisibleHandler(browse),
			GetLeadAccount:         getAccount,
			ListEntitlements:       query.NewListEntitlementsHandler(accountReader, now),
			GetEntitlement:         query.NewGetEntitlementHandler(accounts, now),
			GetPurchase:            query.NewGetPurchaseHandler(purchases, now),
			ListPurchases:          query.NewListPurchasesHandler(purchases, now),
			ListWalletEntries:      query.NewListWalletEntriesHandler(adapters.NewWalletEntryReader(pool, tx)),
			ListUploads:            query.NewListUploadsHandler(uploadReader),
			GetUpload:              query.NewGetUploadHandler(uploadReader),
			ListCatalogue:          query.NewListCatalogueHandler(catalogue),
			GetCatalogueLead:       query.NewGetCatalogueLeadHandler(catalogue),
			GetTiers:               query.NewGetTiersHandler(catalogue),
			GetDiscountRule:        query.NewGetDiscountRuleHandler(catalogue),
		},
	}
}
