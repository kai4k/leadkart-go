// wire_exports.go — the worker side of the exports module (ADR 0094): the build of each asked export
// and the daily purge of old requests.
package main

import (
	"fmt"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	exportsbuilders "github.com/leadkart/leadkart-go/internal/exports/ports/builders"
	exportsservice "github.com/leadkart/leadkart-go/internal/exports/service"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/listregistry"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

func wireExports(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	builds := exportsadapters.NewBuildEnqueuer()
	files, err := exportBuilders(deps)
	if err != nil {
		return moduleWiring{}, err
	}
	module := exportsservice.NewWorker(deps.Tx, deps.ExportFiles, builds, exportsbuilders.From(files...), deps.Now, deps.Log)
	if err := river.AddWorkerSafely(workers, module.Build); err != nil {
		return moduleWiring{}, fmt.Errorf("register export build worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, module.Purge); err != nil {
		return moduleWiring{}, fmt.Errorf("register export purge worker: %w", err)
	}
	return moduleWiring{
		handlers:  module.Handlers,
		periodics: module.Periodics,
		bind:      func(c *jobs.Client) { builds.Bind(c) },
	}, nil
}

// exportQueues are the river queues of the worker host: the default one, and the builds' own so a
// long export never holds the other jobs back.
func exportQueues() map[string]river.QueueConfig {
	return map[string]river.QueueConfig{
		river.QueueDefault:     {MaxWorkers: 10},
		exportsjobs.QueueBuild: {MaxWorkers: exportsjobs.BuildWorkers},
	}
}

// exportBuilders are the builders of every file the export job writes, over the worker's own composition.
func exportBuilders(deps hostDeps) ([]tablehttp.Builder, error) {
	returns := purchasequery.NewItc04Handler(purchaseadapters.JobWorkReader{Reader: purchaseadapters.NewReader(deps.Pool, deps.Tx)},
		bridges.NewPurchaseCompany(deps.Tx))
	// the lists' own parsers read the stored asks, and they take only sealed list specs
	if err := listregistry.Seal(); err != nil {
		return nil, fmt.Errorf("seal list specs: %w", err)
	}
	api := host.Deps{Pool: deps.Pool, Tx: deps.Tx, Now: deps.Now, Log: deps.Log}
	return host.ExportBuilders(deps.Log, deps.Now, host.ExportSources{
		ITC04: returns, Orders: bridges.NewOrdersLists(deps.Tx, deps.Now, deps.Tree),
		Crm: bridges.NewCrmLists(deps.Tx, deps.Now, deps.Tree), CrmNames: bridges.NewMemberNames(deps.Tx),
		Inventory: bridges.NewInventoryLists(deps.Tx, deps.Now), Purchase: bridges.NewPurchaseLists(deps.Tx, deps.Now),
		Dispatch: host.WireDispatch(api), Analytics: host.WireAnalytics(api), People: workerPeople(deps),
	}), nil
}
