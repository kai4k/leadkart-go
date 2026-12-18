// wire_platform.go — the worker side of the Platform module.
package main

import (
	"slices"
	"time"

	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformsubscribers "github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

// wirePlatform wires Platform's subscribers: identity.tenant_registered.v1 → a paid, empty lead account for the new
// company; identity.tenant_profile_updated.v1 → the account's company name follows the profile; and the lead purchase
// saga (ADR 0086): platform.lead_purchase_requested.v1 → the account answers (a charge or a recorded decline),
// platform.lead_purchase_charged.v1 → the lead confirms, platform.lead_purchase_declined.v1 → the lead fails the purchase
// and releases its slot. And platform.contact_do_not_contact_set.v1 → every lead of the number
// comes off the marketplace, and platform.contact_verified.v1 → the verified contact's lead is published, applied by the register's version. Each step is its own transaction on one aggregate.
func wirePlatform(deps hostDeps) moduleWiring {
	pool, tx := deps.Pool, deps.Tx
	accounts := platformadapters.NewLeadAccountRepository(pool, tx)
	leads := platformadapters.NewPlatformLeadRepository(pool, tx)
	outboxEnq := platformadapters.NewOutboxEnqueuer()
	registered := platformsubscribers.NewTenantRegisteredIngestor(
		platformcommand.NewInitialiseLeadAccountHandler(accounts, time.Now))
	renamed := platformsubscribers.NewTenantProfileUpdatedIngestor(platformcommand.NewRenameLeadAccountHandler(accounts))
	purchases := platformsubscribers.NewPurchaseSagaSubscriber(
		platformcommand.NewChargeAccountHandler(tx, accounts, outboxEnq, time.Now),
		platformcommand.NewConfirmPurchaseHandler(tx, leads, outboxEnq, time.Now),
		platformcommand.NewFailPurchaseHandler(leads, time.Now))
	contacts := platformadapters.NewUnverifiedContactRepository(pool, tx)
	publish := platformsubscribers.NewPublishLeadOnContactVerified(platformcommand.NewPublishLeadHandler(tx, contacts, leads, outboxEnq, time.Now))
	return moduleWiring{handlers: slices.Concat(platformsubscribers.Handlers(registered, renamed, purchases,
		platformsubscribers.NewUnlistLeadOnDoNotContact(platformcommand.NewFollowDoNotContactHandler(leads, leads, time.Now))),
		platformsubscribers.SupplyHandlers(publish))}
}
