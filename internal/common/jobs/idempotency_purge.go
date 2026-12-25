package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"
)

// idempotencyPurgeInterval is how often expired X-Command-Id replay records are dropped.
const idempotencyPurgeInterval = time.Hour

// IdempotencyPurgeJob is the river.JobArgs payload (empty: it works against the clock).
type IdempotencyPurgeJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (IdempotencyPurgeJob) Kind() string { return "common.idempotency_purge" }

// IdempotencyPurgePeriodicJob is the periodic registration the worker passes to river. It runs at
// start too: river keeps no schedule across restarts.
func IdempotencyPurgePeriodicJob() *river.PeriodicJob {
	return river.NewPeriodicJob(
		river.PeriodicInterval(idempotencyPurgeInterval),
		func() (river.JobArgs, *river.InsertOpts) { return IdempotencyPurgeJob{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true},
	)
}

// IdempotencyPurger drops the replay records expired at now and returns how many.
// Consumer-defined; idempotency.PostgresStore implements it.
type IdempotencyPurger interface {
	Purge(ctx context.Context, now time.Time) (int, error)
}

// IdempotencyPurgeWorker is the river.Worker for [IdempotencyPurgeJob]. Expired replay records
// are technical expiry, not business data (ADR 0071).
//
// river:idempotent - deletes only expired rows, so a retry or an overlapping run finds less.
type IdempotencyPurgeWorker struct {
	river.WorkerDefaults[IdempotencyPurgeJob]

	purger IdempotencyPurger
	log    *slog.Logger
	now    func() time.Time
}

// NewIdempotencyPurgeWorker wires the worker. now is the explicit clock (required).
func NewIdempotencyPurgeWorker(purger IdempotencyPurger, log *slog.Logger, now func() time.Time) *IdempotencyPurgeWorker {
	if purger == nil {
		panic("jobs: NewIdempotencyPurgeWorker purger required")
	}
	if log == nil {
		panic("jobs: NewIdempotencyPurgeWorker log required")
	}
	if now == nil {
		panic("jobs: NewIdempotencyPurgeWorker clock required")
	}
	return &IdempotencyPurgeWorker{purger: purger, log: log, now: now}
}

// Work drops the expired records.
func (w *IdempotencyPurgeWorker) Work(ctx context.Context, _ *river.Job[IdempotencyPurgeJob]) error {
	n, err := w.purger.Purge(ctx, w.now())
	if err != nil {
		return fmt.Errorf("idempotency purge: %w", err)
	}
	if n > 0 {
		w.log.InfoContext(ctx, "idempotency purge complete", "purged", n)
	}
	return nil
}
