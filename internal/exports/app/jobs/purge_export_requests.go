package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

// RequestRetention is how long a request row is kept: it is a work item, not a business record. Its
// file goes earlier, once it can no longer be downloaded ([exportrequest.TTL]).
const RequestRetention = 7 * 24 * time.Hour

const purgeTimeout = 10 * time.Minute

// OldRequests reads and removes old request rows and expired files. The listing is the one cross-tenant read; each
// delete runs under its own tenant's scope.
type OldRequests interface {
	ListTenantsBefore(ctx context.Context, before time.Time) ([]uuid.UUID, error)
	DeleteBefore(ctx context.Context, tenantID uuid.UUID, rowsBefore, filesBefore time.Time) error
}

// PurgeJob is the hourly purge of expired export files and old request rows.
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

// Work deletes every company's expired files and its requests older than [RequestRetention]. One
// company's failure is logged and left to the next run.
func (w *PurgeWorker) Work(ctx context.Context, _ *river.Job[PurgeJob]) error {
	now := w.now()
	rowsBefore, filesBefore := now.Add(-RequestRetention), now.Add(-exportrequest.TTL)
	// A file is older than the request that asked for it, so these include every company with one due.
	tenants, err := w.requests.ListTenantsBefore(ctx, filesBefore)
	if err != nil {
		return fmt.Errorf("purge export requests: list tenants: %w", err)
	}
	var failed []error
	for _, id := range tenants {
		if err := w.requests.DeleteBefore(ctx, id, rowsBefore, filesBefore); err != nil {
			failed = append(failed, fmt.Errorf("tenant %s: %w", id, err))
		}
	}
	if len(failed) > 0 {
		w.log.ErrorContext(ctx, "exports: purge left rows until the next run", "failed", len(failed), "err", errors.Join(failed...))
	}
	return nil
}

// PeriodicJob is the hourly registration, run at every start too (river keeps no schedule across restarts).
func PeriodicJob() *river.PeriodicJob {
	return river.NewPeriodicJob(
		river.PeriodicInterval(time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return PurgeJob{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true},
	)
}
