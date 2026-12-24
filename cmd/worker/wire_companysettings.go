// wire_companysettings.go — the worker side of the company settings module (ADR 0070).
package main

import (
	"fmt"
	"time"

	"github.com/riverqueue/river"

	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsjobs "github.com/leadkart/leadkart-go/internal/companysettings/app/jobs"
	companysettingsservice "github.com/leadkart/leadkart-go/internal/companysettings/service"
	documentsadapters "github.com/leadkart/leadkart-go/internal/documents/adapters"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
)

// wireCompanySettings wires identity.tenant_registered.v1 -> seed version 1 of the tenant's commerce
// policy through the normal path (history + policy_changed event, so Orders and Inventory learn it
// too); the daily job re-announces every stored version so a dead-lettered event cannot leave a
// replica stale for long.
func wireCompanySettings(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	application := companysettingsservice.NewApplication(pool, tx, companysettingsservice.Neighbours{
		ScheduleUsage: bridges.NewScheduleUsage(tx),
		NumberSeries:  bridges.NewNumberSeries(tx, time.Now),
		Files:         bridges.FileInfo{Files: documentsquery.NewFileInfoHandler(documentsadapters.NewFileRepository(tx))},
	}, time.Now)
	companysettingsStoredTenants := companysettingsadapters.NewStoredTenantsLister(pool, tx)
	// companysettings: daily republish of every stored commerce policy (ADR 0070).
	if err := river.AddWorkerSafely(workers, companysettingsjobs.NewRepublishWorker(companysettingsStoredTenants, application.Commands.Republish, logger)); err != nil {
		return moduleWiring{}, fmt.Errorf("register companysettings republish worker: %w", err)
	}
	return moduleWiring{
		handlers:  companysettingsservice.NewEventHandlers(application),
		periodics: []*river.PeriodicJob{companysettingsjobs.PeriodicJob()},
	}, nil
}
