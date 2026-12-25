package service

import (
	"slices"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

// uploadVerifyPage is how many of an approved upload's contacts one read of it returns.
const uploadVerifyPage = 100

// NewEventHandlers wires what Platform does when an event arrives, and counts its stalled purchases: identity.tenant_registered.v1 → a paid, empty lead account for the new
// company; identity.tenant_profile_updated.v1 → the account's company name follows the profile; and the lead purchase
// saga (ADR 0086): platform.lead_purchase_requested.v1 → the account answers (a charge or a recorded decline),
// platform.lead_purchase_charged.v1 → the lead confirms, platform.lead_purchase_declined.v1 → the lead fails the purchase
// and releases its slot. And platform.contact_do_not_contact_set.v1 → every lead of the number
// comes off the marketplace, and platform.contact_verified.v1 → the verified contact's lead is published, applied by the register's version. And platform.contact_upload_approved.v1 → the upload's open contacts are verified, each in its own transaction. Each step is its own transaction on one aggregate. And crm.leads_registered.v1 (a bought lead) and crm.purchase_attached.v1 → the purchase records the CRM lead it landed on. And crm.customer_phones_set.v1 → the company is no longer offered the listings of those numbers.
func NewEventHandlers(pool *pgxpool.Pool, tx *pg.Transactor) (map[string]messaging.StallCounter, []cqrs.EventHandler) {
	accounts := adapters.NewLeadAccountRepository(pool, tx)
	leads := adapters.NewPlatformLeadRepository(pool, tx)
	outboxEnq := adapters.NewOutboxEnqueuer()
	registered := subscribers.NewTenantRegisteredIngestor(
		command.NewInitialiseLeadAccountHandler(accounts, time.Now))
	renamed := subscribers.NewTenantProfileUpdatedIngestor(command.NewRenameLeadAccountHandler(accounts))
	purchases := subscribers.NewPurchaseSagaSubscriber(
		command.NewChargeAccountHandler(tx, accounts, outboxEnq, time.Now),
		command.NewConfirmPurchaseHandler(tx, leads, outboxEnq, time.Now),
		command.NewFailPurchaseHandler(leads, time.Now))
	contacts := adapters.NewUnverifiedContactRepository(pool, tx)
	publish := subscribers.NewPublishLeadOnContactVerified(command.NewPublishLeadHandler(tx, contacts, adapters.NewMobileRegistry(pool), leads, outboxEnq, time.Now))
	verifyUpload := subscribers.NewVerifyUploadContacts(command.NewVerifyUploadContactsHandler(
		adapters.NewContactUploadReader(pool, tx),
		command.NewVerifyUploadContactHandler(tx, contacts, adapters.NewVerificationCallRepository(pool, tx), adapters.NewLeadTierReader(pool), outboxEnq, time.Now, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }),
		uploadVerifyPage))
	reverify := subscribers.NewReverifyLeadOnContactReverified(command.NewReverifyLeadHandler(leads))
	linkPurchase := command.NewLinkPurchaseToCrmHandler(leads, leads)
	return map[string]messaging.StallCounter{"platform.lead_purchase": leads.CountStalledPurchases}, slices.Concat(subscribers.Handlers(registered, renamed, purchases,
		subscribers.NewUnlistLeadOnDoNotContact(command.NewFollowDoNotContactHandler(leads, leads, time.Now))),
		subscribers.SupplyHandlers(publish, verifyUpload, reverify),
		subscribers.CrmPurchaseLinkHandlers(subscribers.NewLinkPurchaseOnCrmLeadRegistered(linkPurchase), subscribers.NewLinkPurchaseOnCrmPurchaseAttached(linkPurchase)),
		subscribers.CustomerPhoneHandlers(subscribers.NewRecordCustomerPhones(command.NewRecordCustomerPhonesHandler(adapters.NewCustomerPhones(pool, tx)))))
}
