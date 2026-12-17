// wire_platform.go — the worker side of the Platform module.
package main

import (
	"time"

	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformsubscribers "github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

// wirePlatform wires Platform's subscribers: identity.tenant_registered.v1 → a paid, empty lead account for the new
// company; identity.tenant_profile_updated.v1 → the account's company name follows the profile. Cross-module
// consumers of the Identity `identity.events` topic; idempotent via natural-key precheck.
func wirePlatform(deps hostDeps) moduleWiring {
	pool, tx := deps.Pool, deps.Tx
	accounts := platformadapters.NewLeadAccountRepository(pool, tx)
	registered := platformsubscribers.NewTenantRegisteredIngestor(
		platformcommand.NewInitialiseLeadAccountHandler(accounts, time.Now))
	renamed := platformsubscribers.NewTenantProfileUpdatedIngestor(platformcommand.NewRenameLeadAccountHandler(accounts))
	return moduleWiring{handlers: platformsubscribers.Handlers(registered, renamed)}
}
