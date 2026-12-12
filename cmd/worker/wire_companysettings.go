// wire_companysettings.go — the worker side of the company settings module (ADR 0070).
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	companysettingsjobs "github.com/leadkart/leadkart-go/internal/companysettings/app/jobs"
	companysettingssubscribers "github.com/leadkart/leadkart-go/internal/companysettings/ports/subscribers"
)

// wireCompanySettings wires identity.tenant_registered.v1 -> seed version 1 of the tenant's commerce
// policy through the normal path (history + policy_changed event, so Orders and Inventory learn it
// too); the daily job re-announces every stored version so a dead-lettered event cannot leave a
// replica stale for long.
func wireCompanySettings(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	companysettingsRepo := companysettingsadapters.NewSettingsRepository(pool, tx)
	companysettingsTenantRegistered := companysettingssubscribers.NewTenantRegisteredSubscriber(
		companysettingscommand.NewSeedSettingsHandler(companysettingsRepo, time.Now), logger)
	companysettingsRepublish := companysettingscommand.NewRepublishHandler(companysettingsRepo, time.Now)
	companysettingsStoredTenants := companysettingsadapters.NewStoredTenantsLister(pool, tx)
	// companysettings: daily republish of every stored commerce policy (ADR 0070).
	if err := river.AddWorkerSafely(workers, companysettingsjobs.NewRepublishWorker(companysettingsStoredTenants, companysettingsRepublish, logger)); err != nil {
		return moduleWiring{}, fmt.Errorf("register companysettings republish worker: %w", err)
	}
	return moduleWiring{
		handlers:  companysettingssubscribers.Handlers(companysettingsTenantRegistered),
		periodics: []*river.PeriodicJob{companysettingsjobs.PeriodicJob()},
	}, nil
}
