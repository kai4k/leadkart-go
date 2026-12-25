// wire_exports.go — the worker side of the exports module (ADR 0094): the build of each asked export
// and the daily purge of old requests.
package main

import (
	"fmt"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	exportsbuilders "github.com/leadkart/leadkart-go/internal/exports/ports/builders"
	exportsservice "github.com/leadkart/leadkart-go/internal/exports/service"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/listregistry"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	peopleports "github.com/leadkart/leadkart-go/internal/people/ports"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	"github.com/leadkart/leadkart-go/internal/purchase/ports/exportfiles"
)

// wireExportStore builds the exports bucket's store; with no object store configured, uploads fail.
func wireExportStore(cfg config.ObjectStoreConfig) (exportsjobs.FilePutter, error) {
	if cfg.Endpoint == "" {
		return objectstore.Unconfigured{}, nil
	}
	cfg.Bucket = cfg.ExportsBucket
	return objectstore.NewS3(cfg)
}

func wireExports(deps hostDeps, workers *river.Workers) (moduleWiring, error) {
	builds := exportsadapters.NewBuildEnqueuer()
	returns := purchasequery.NewItc04Handler(purchaseadapters.JobWorkReader{Reader: purchaseadapters.NewReader(deps.Pool, deps.Tx)},
		bridges.NewPurchaseCompany(deps.Tx))
	// the lists' own parsers read the stored asks, and they take only sealed list specs
	if err := listregistry.Seal(); err != nil {
		return moduleWiring{}, fmt.Errorf("seal list specs: %w", err)
	}
	lists := bridges.NewOrdersLists(deps.Tx, deps.Now, deps.Tree)
	documents, err := workerDocuments(deps)
	if err != nil {
		return moduleWiring{}, err
	}
	// the reports' exporter also prints PDF
	reports := tablehttp.NewExporter(deps.Log, deps.Now).WithPrinter(bridges.ReportPrinter(documents.Queries.RenderUnarchived))
	files := append([]tablehttp.Builder{exportfiles.ITC04(returns)},
		ordersports.ExportBuilders(reports, lists, deps.Log)...)
	files = append(files, ordersports.ReturnBuilders(tablehttp.NewExporter(deps.Log, deps.Now), lists)...)
	files = append(files, crmports.ExportBuilders(tablehttp.NewExporter(deps.Log, deps.Now),
		bridges.NewCrmLists(deps.Tx, deps.Now, deps.Tree), bridges.NewMemberNames(deps.Tx), deps.Log)...)
	files = append(files, inventoryports.ExportBuilders(tablehttp.NewExporter(deps.Log, deps.Now),
		bridges.NewInventoryLists(deps.Tx, deps.Now), deps.Log)...)
	files = append(files, purchaseports.ExportBuilders(reports,
		bridges.NewPurchaseLists(deps.Tx, deps.Now), deps.Log)...)
	files = append(files, peopleports.ExportBuilders(tablehttp.NewExporter(deps.Log, deps.Now),
		workerPeople(deps), deps.Log)...)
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
