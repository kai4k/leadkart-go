// wire_platform.go — the worker side of the Platform module.
package main

import (
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	platformsubscribers "github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

// wirePlatform wires Platform's subscribers: identity.tenant_registered.v1 → a paid, empty lead account for the new
// company; identity.tenant_profile_updated.v1 → the account's company name follows the profile; and the lead purchase
// saga (ADR 0086): platform.lead_purchase_requested.v1 → the account answers (a charge or a recorded decline),
// platform.lead_purchase_charged.v1 → the lead confirms, platform.lead_purchase_declined.v1 → the lead fails the purchase
// and releases its slot. And platform.contact_do_not_contact_set.v1 → every lead of the number
// comes off the marketplace, and platform.contact_verified.v1 → the verified contact's lead is published, applied by the register's version. And platform.contact_upload_approved.v1 → the upload's open contacts are verified, each in its own transaction. Each step is its own transaction on one aggregate. And crm.leads_registered.v1 and crm.lead_phone_changed.v1 → the projection of the numbers each company's CRM holds (marketplace "already in your CRM"), a row per lead replaced by the newest event. And crm.leads_registered.v1 (a bought lead) and crm.purchase_attached.v1 → the purchase records the CRM lead it landed on.
// uploadVerifyPage is how many of an approved upload's contacts one read of it returns.
const uploadVerifyPage = 100

func wirePlatform(deps hostDeps) moduleWiring {
	pool, tx := deps.Pool, deps.Tx
	accounts := platformadapters.NewLeadAccountRepository(pool, tx)
	phoneKeyer := platformadapters.NewPhoneKeyer(deps.PhoneKeySecret)
	leads := platformadapters.NewPlatformLeadRepository(pool, tx, platformadapters.WithPhoneKeyer(phoneKeyer))
	outboxEnq := platformadapters.NewOutboxEnqueuer()
	registered := platformsubscribers.NewTenantRegisteredIngestor(
		platformcommand.NewInitialiseLeadAccountHandler(accounts, time.Now))
	renamed := platformsubscribers.NewTenantProfileUpdatedIngestor(platformcommand.NewRenameLeadAccountHandler(accounts))
	purchases := platformsubscribers.NewPurchaseSagaSubscriber(
		platformcommand.NewChargeAccountHandler(tx, accounts, outboxEnq, time.Now),
		platformcommand.NewConfirmPurchaseHandler(tx, leads, outboxEnq, time.Now),
		platformcommand.NewFailPurchaseHandler(leads, time.Now))
	contacts := platformadapters.NewUnverifiedContactRepository(pool, tx)
	publish := platformsubscribers.NewPublishLeadOnContactVerified(platformcommand.NewPublishLeadHandler(tx, contacts, platformadapters.NewMobileRegistry(pool), leads, outboxEnq, time.Now))
	verifyUpload := platformsubscribers.NewVerifyUploadContacts(platformcommand.NewVerifyUploadContactsHandler(
		platformadapters.NewContactUploadReader(pool, tx),
		platformcommand.NewVerifyUploadContactHandler(tx, contacts, platformadapters.NewLeadTierReader(pool), outboxEnq, time.Now, func() platformlead.ID { return platformlead.ID(ids.NewV7().String()) }),
		uploadVerifyPage))
	linkPurchase := platformcommand.NewLinkPurchaseToCrmHandler(leads, leads)
	projectPhones := platformcommand.NewProjectLeadPhonesHandler(platformadapters.NewTenantLeadPhones(pool, tx, phoneKeyer), time.Now)
	return moduleWiring{handlers: slices.Concat(platformsubscribers.Handlers(registered, renamed, purchases,
		platformsubscribers.NewUnlistLeadOnDoNotContact(platformcommand.NewFollowDoNotContactHandler(leads, leads, time.Now))),
		platformsubscribers.SupplyHandlers(publish, verifyUpload),
		platformsubscribers.CrmPhoneHandlers(platformsubscribers.NewProjectCrmLeadPhones(projectPhones), platformsubscribers.NewProjectCrmLeadPhoneChange(projectPhones)),
		platformsubscribers.CrmPurchaseLinkHandlers(platformsubscribers.NewLinkPurchaseOnCrmLeadRegistered(linkPurchase), platformsubscribers.NewLinkPurchaseOnCrmPurchaseAttached(linkPurchase)))}
}
