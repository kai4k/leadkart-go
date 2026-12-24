// Package service builds the exports module from what the composition roots give it (ADR 0062).
package service

import (
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/exports/adapters"
	"github.com/leadkart/leadkart-go/internal/exports/app"
	"github.com/leadkart/leadkart-go/internal/exports/app/jobs"
	"github.com/leadkart/leadkart-go/internal/exports/app/query"
	"github.com/leadkart/leadkart-go/internal/exports/ports/subscribers"
)

// NewApplication builds the API side.
func NewApplication(tx *pg.Transactor, store query.ObjectReader, builders []app.Builder, now func() time.Time) app.Application {
	return app.New(adapters.NewExportRequestRepository(tx), store, builders, now)
}

// Worker is the worker side: the jobs river runs and the handlers the router runs.
type Worker struct {
	Build     *jobs.BuildWorker
	Purge     *jobs.PurgeWorker
	Handlers  []cqrs.EventHandler
	Periodics []*river.PeriodicJob
}

// NewWorker builds the worker side. builders are the other modules' files.
func NewWorker(tx *pg.Transactor, files jobs.FilePutter, builds jobs.BuildEnqueuer, builders []app.Builder, now func() time.Time, log *slog.Logger) Worker {
	requests := adapters.NewExportRequestRepository(tx)
	return Worker{
		Build:     jobs.NewBuildWorker(requests, files, builders, now, log),
		Purge:     jobs.NewPurgeWorker(requests, now, log),
		Handlers:  subscribers.Handlers(subscribers.NewExportRequestedSubscriber(builds)),
		Periodics: []*river.PeriodicJob{jobs.PeriodicJob()},
	}
}
