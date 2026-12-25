package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"
)

// RetentionPurgeJob is the river.JobArgs payload (empty: it works against the clock).
type RetentionPurgeJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (RetentionPurgeJob) Kind() string { return "common.retention_purge" }

// RetentionPurgePeriodicJob runs the purge daily, and at worker start: river keeps no
// schedule across restarts, so a worker redeployed daily would otherwise never run it.
func RetentionPurgePeriodicJob() *river.PeriodicJob {
	return river.NewPeriodicJob(
		river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return RetentionPurgeJob{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true},
	)
}

// Purge deletes the technical rows of one table that are past their retention at now,
// and returns how many.
type Purge func(ctx context.Context, now time.Time) (int, error)

// RetentionPurgeWorker is the river.Worker for [RetentionPurgeJob].
//
// river:idempotent - deletes only rows past their retention, so a retry or an
// overlapping run only finds less to delete.
type RetentionPurgeWorker struct {
	river.WorkerDefaults[RetentionPurgeJob]

	log    *slog.Logger
	now    func() time.Time
	purges []Purge
}

// NewRetentionPurgeWorker wires the worker. now is the explicit clock (required).
func NewRetentionPurgeWorker(log *slog.Logger, now func() time.Time, purges ...Purge) *RetentionPurgeWorker {
	if log == nil || now == nil || len(purges) == 0 {
		panic("jobs: NewRetentionPurgeWorker requires log, clock, purges")
	}
	return &RetentionPurgeWorker{log: log, now: now, purges: purges}
}

// Timeout bounds one run.
// shortcut: each purge is one statement; batch them if a run ever nears this.
func (*RetentionPurgeWorker) Timeout(*river.Job[RetentionPurgeJob]) time.Duration {
	return 5 * time.Minute
}

// Work runs every purge; one that fails does not stop the others.
func (w *RetentionPurgeWorker) Work(ctx context.Context, _ *river.Job[RetentionPurgeJob]) error {
	var total int
	var errs []error
	for _, purge := range w.purges {
		n, err := purge(ctx, w.now())
		total += n
		errs = append(errs, err)
	}
	if total > 0 {
		w.log.InfoContext(ctx, "retention purge complete", "deleted", total)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("retention purge: %w", err)
	}
	return nil
}
