package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
)

// RequestRetention is how long a request row is kept: it is a work item, not a business record. The
// file itself expires earlier, by the bucket's lifecycle.
const RequestRetention = 7 * 24 * time.Hour

const purgeTimeout = 10 * time.Minute

// OldRequests reads and removes old request rows. The listing is the one cross-tenant read; each
// delete runs under its own tenant's scope.
type OldRequests interface {
	ListTenantsBefore(ctx context.Context, before time.Time) ([]uuid.UUID, error)
	DeleteBefore(ctx context.Context, tenantID uuid.UUID, before time.Time) error
}

// PurgeJob is the daily purge of old request rows.
//
// river:idempotent — deleting what is already gone is a no-op.
type PurgeJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (PurgeJob) Kind() string { return "exports.purge_requests" }

// PurgeWorker runs [PurgeJob].
type PurgeWorker struct {
	river.WorkerDefaults[PurgeJob]
	requests OldRequests
	now      func() time.Time
	log      *slog.Logger
}

// NewPurgeWorker wires the worker.
func NewPurgeWorker(requests OldRequests, now func() time.Time, log *slog.Logger) *PurgeWorker {
	if requests == nil || now == nil || log == nil {
		panic("jobs: NewPurgeWorker requests, now and log required")
	}
	return &PurgeWorker{requests: requests, now: now, log: log}
}

// Timeout bounds one sweep.
func (*PurgeWorker) Timeout(*river.Job[PurgeJob]) time.Duration { return purgeTimeout }

// Work deletes every company's requests older than [RequestRetention]. One company's failure is
// logged and left to the next run.
func (w *PurgeWorker) Work(ctx context.Context, _ *river.Job[PurgeJob]) error {
	before := w.now().Add(-RequestRetention)
	tenants, err := w.requests.ListTenantsBefore(ctx, before)
	if err != nil {
		return fmt.Errorf("purge export requests: list tenants: %w", err)
	}
	var failed []error
	for _, id := range tenants {
		if err := w.requests.DeleteBefore(ctx, id, before); err != nil {
			failed = append(failed, fmt.Errorf("tenant %s: %w", id, err))
		}
	}
	if len(failed) > 0 {
		w.log.ErrorContext(ctx, "exports: purge left rows until the next run", "failed", len(failed), "err", errors.Join(failed...))
	}
	return nil
}

// PeriodicJob is the daily registration, run at every start too (river keeps no schedule across restarts).
func PeriodicJob() *river.PeriodicJob {
	return river.NewPeriodicJob(
		river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return PurgeJob{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true},
	)
}
