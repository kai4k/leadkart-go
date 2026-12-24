// wire_exports.go — the worker side of the exports module (ADR 0094): the build of each asked export
// and the daily purge of old requests.
package main

import (
	"fmt"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	exportsadapters "github.com/leadkart/leadkart-go/internal/exports/adapters"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
	exportsjobs "github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	exportssubscribers "github.com/leadkart/leadkart-go/internal/exports/ports/subscribers"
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
	requests := exportsadapters.NewExportRequestRepository(deps.Tx)
	var builders []exportsapp.Builder
	if err := river.AddWorkerSafely(workers, exportsjobs.NewBuildWorker(requests, deps.ExportFiles, builders, deps.Now, deps.Log)); err != nil {
		return moduleWiring{}, fmt.Errorf("register export build worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, exportsjobs.NewPurgeWorker(exportsadapters.NewExportRequestRepository(deps.Tx), deps.Now, deps.Log)); err != nil {
		return moduleWiring{}, fmt.Errorf("register export purge worker: %w", err)
	}
	return moduleWiring{
		handlers:  exportssubscribers.Handlers(exportssubscribers.NewExportRequestedSubscriber(builds)),
		periodics: []*river.PeriodicJob{exportsjobs.PeriodicJob()},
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
