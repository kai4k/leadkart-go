package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/taskseries"
)

// SeriesScanInterval is how late an occurrence can be.
const SeriesScanInterval = 15 * time.Minute

// SeriesScanBatchSize caps the series of one tick; the next tick takes the rest.
const SeriesScanBatchSize = 500

// DueSeriesLister lists the active series whose next date is reached, in every company.
type DueSeriesLister interface {
	ListDue(ctx context.Context, asOf time.Time, limit int) ([]*taskseries.Series, error)
}

// SeriesOccurrer raises one occurrence in its own company transaction.
type SeriesOccurrer interface {
	Handle(ctx context.Context, cmd command.OccurSeriesCommand) error
}

// SeriesScanJob is the river.JobArgs payload.
type SeriesScanJob struct{}

// Kind returns the river-stable job kind.
func (SeriesScanJob) Kind() string { return "tasks.series_scan" }

// SeriesScanWorker is the river.Worker for [SeriesScanJob].
type SeriesScanWorker struct {
	river.WorkerDefaults[SeriesScanJob]

	repo  DueSeriesLister
	occur SeriesOccurrer
	log   *slog.Logger
	now   func() time.Time
}

// NewSeriesScanWorker wires the worker.
func NewSeriesScanWorker(repo DueSeriesLister, occur SeriesOccurrer, log *slog.Logger, now func() time.Time) *SeriesScanWorker {
	if repo == nil || occur == nil || log == nil || now == nil {
		panic("jobs: NewSeriesScanWorker dependencies required")
	}
	return &SeriesScanWorker{repo: repo, occur: occur, log: log, now: now}
}

// Work raises what is due; one failing series does not stop the rest.
func (w *SeriesScanWorker) Work(ctx context.Context, _ *river.Job[SeriesScanJob]) error {
	// the latest business day anywhere (UTC+14); each company's own day is checked when it occurs
	due, err := w.repo.ListDue(ctx, expiry.BusinessDay(w.now(), 14*60), SeriesScanBatchSize)
	if err != nil {
		return fmt.Errorf("tasks series_scan: list: %w", err)
	}
	for _, s := range due {
		if err := w.occur.Handle(ctx, command.OccurSeriesCommand{TenantID: s.TenantID(), SeriesID: s.ID()}); err != nil {
			w.log.ErrorContext(ctx, "tasks series_scan: occur",
				"err", err, "series_id", s.ID().String(), "tenant_id", s.TenantID().String())
		}
	}
	return nil
}
