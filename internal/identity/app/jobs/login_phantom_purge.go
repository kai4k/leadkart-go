// Package jobs holds the Identity module's River background jobs.
package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"
)

// LoginPhantomPurgeInterval is how often the purge runs. Five minutes keeps the
// table within one lockout window of its live size (ADR 0068 D12; the migration
// states the worst-case row count under the per-client limits).
const LoginPhantomPurgeInterval = 5 * time.Minute

// LoginPhantomPurgeBatchSize bounds one DELETE; the job repeats until a batch
// comes back short, so a backlog drains without one long-held lock.
const LoginPhantomPurgeBatchSize = 5_000

// loginPhantomPurgeMaxBatches caps one run so a flood cannot pin the worker: the
// next tick continues. 200 x 5,000 = 1,000,000 rows a run.
const loginPhantomPurgeMaxBatches = 200

// loginPhantomPurgeTimeout is the River per-job timeout.
const loginPhantomPurgeTimeout = 2 * time.Minute

// LoginPhantomPurgeJob is the river.JobArgs payload (empty: it works against
// constants).
type LoginPhantomPurgeJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (LoginPhantomPurgeJob) Kind() string { return "identity.login_phantom_purge" }

// PhantomPurger deletes up to batch dead rows of the phantom failed-login counter
// (window and lock both passed) and returns how many. Consumer-defined; the
// Postgres adapter implements it.
type PhantomPurger interface {
	PurgeExpired(ctx context.Context, now time.Time, batch int) (int64, error)
}

// LoginPhantomPurgeWorker is the river.Worker for [LoginPhantomPurgeJob].
//
// river:idempotent - deleting rows that are already dead is a no-op, so a retry or
// an overlapping run only finds less to delete.
type LoginPhantomPurgeWorker struct {
	river.WorkerDefaults[LoginPhantomPurgeJob]

	purger PhantomPurger
	// alsoPurging are the other counters this run empties (the known browsers' rows of
	// identity.login_device_failures), each in its own bounded batches.
	alsoPurging []PhantomPurger
	log         *slog.Logger
	now         func() time.Time
}

// NewLoginPhantomPurgeWorker wires the worker. now is the explicit clock (nil =
// time.Now).
func NewLoginPhantomPurgeWorker(purger PhantomPurger, log *slog.Logger, now func() time.Time) *LoginPhantomPurgeWorker {
	if purger == nil {
		panic("jobs: NewLoginPhantomPurgeWorker purger required")
	}
	if log == nil {
		panic("jobs: NewLoginPhantomPurgeWorker log required")
	}
	if now == nil {
		panic("jobs: NewLoginPhantomPurgeWorker now required")
	}
	return &LoginPhantomPurgeWorker{purger: purger, log: log, now: now}
}

// AlsoPurging adds a counter whose dead rows this run deletes too, in bounded batches of its own: the
// known browsers' failed-password counters (ADR 0079 amendment), counters like the phantom's, long past
// their window.
func (w *LoginPhantomPurgeWorker) AlsoPurging(p PhantomPurger) *LoginPhantomPurgeWorker {
	if p == nil {
		panic("jobs: AlsoPurging purger required")
	}
	w.alsoPurging = append(w.alsoPurging, p)
	return w
}

// Timeout bounds one run.
func (*LoginPhantomPurgeWorker) Timeout(*river.Job[LoginPhantomPurgeJob]) time.Duration {
	return loginPhantomPurgeTimeout
}

// Work deletes dead rows in bounded batches until a batch is short.
func (w *LoginPhantomPurgeWorker) Work(ctx context.Context, _ *river.Job[LoginPhantomPurgeJob]) error {
	now := w.now()
	var total int64
	for _, p := range append([]PhantomPurger{w.purger}, w.alsoPurging...) {
		n, err := purgeInBatches(ctx, p, now)
		if err != nil {
			return fmt.Errorf("login phantom purge: %w", err)
		}
		total += n
	}
	w.log.InfoContext(ctx, "login phantom purge complete", "rows_deleted", total)
	return nil
}

// purgeInBatches empties one counter's dead rows, at most loginPhantomPurgeMaxBatches batches a run.
func purgeInBatches(ctx context.Context, p PhantomPurger, now time.Time) (int64, error) {
	var total int64
	for range loginPhantomPurgeMaxBatches {
		n, err := p.PurgeExpired(ctx, now, LoginPhantomPurgeBatchSize)
		if err != nil {
			return total, err
		}
		total += n
		if n < LoginPhantomPurgeBatchSize {
			break
		}
	}
	return total, nil
}
