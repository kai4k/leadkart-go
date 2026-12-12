// wire_platform.go — the worker side of the Platform module.
package main

import (
	"time"

	platformadapters "github.com/leadkart/leadkart-go/internal/platform/adapters"
	platformcommand "github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformsubscribers "github.com/leadkart/leadkart-go/internal/platform/ports/subscribers"
)

// wirePlatform wires Platform's subscriber: identity.tenant_registered.v1 → init a zero-balance
// LeadCredit row for the new tenant (BRD §6.2). Cross-module consumer of the Identity
// `identity.events` topic; idempotent via natural-key precheck.
func wirePlatform(deps hostDeps) moduleWiring {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	platformCredits := platformadapters.NewLeadCreditRepository(pool, tx)
	platformTenantRegistered := platformsubscribers.NewTenantRegisteredIngestor(
		platformcommand.NewInitialiseLeadCreditsHandler(tx, platformCredits, time.Now), logger)
	return moduleWiring{handlers: platformsubscribers.Handlers(platformTenantRegistered)}
}
