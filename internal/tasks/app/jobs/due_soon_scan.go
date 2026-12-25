package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// DueSoonScanInterval is how late a reminder can be.
const DueSoonScanInterval = 5 * time.Minute

// DueSoonScanBatchSize caps the reminders of one tick; the next tick takes the rest.
const DueSoonScanBatchSize = 500

// DueSoonLister lists the work whose reminder is due and not yet sent, in every company.
type DueSoonLister interface {
	ListDueSoon(ctx context.Context, asOf time.Time, limit int) ([]*workitem.WorkItem, error)
}

// Reminder records one reminder in its own company transaction.
type Reminder interface {
	Handle(ctx context.Context, cmd command.MarkRemindedCommand) error
}

// DueSoonScanJob is the river.JobArgs payload.
type DueSoonScanJob struct{}

// Kind returns the river-stable job kind.
func (DueSoonScanJob) Kind() string { return "tasks.due_soon_scan" }

// DueSoonScanWorker is the river.Worker for [DueSoonScanJob].
type DueSoonScanWorker struct {
	river.WorkerDefaults[DueSoonScanJob]

	repo   DueSoonLister
	remind Reminder
	log    *slog.Logger
	now    func() time.Time
}

// NewDueSoonScanWorker wires the worker.
func NewDueSoonScanWorker(repo DueSoonLister, remind Reminder, log *slog.Logger, now func() time.Time) *DueSoonScanWorker {
	if repo == nil || remind == nil || log == nil || now == nil {
		panic("jobs: NewDueSoonScanWorker dependencies required")
	}
	return &DueSoonScanWorker{repo: repo, remind: remind, log: log, now: now}
}

// Work executes one scan pass; one failing task does not stop the rest.
func (w *DueSoonScanWorker) Work(ctx context.Context, _ *river.Job[DueSoonScanJob]) error {
	due, err := w.repo.ListDueSoon(ctx, w.now().UTC(), DueSoonScanBatchSize)
	if err != nil {
		return fmt.Errorf("tasks due_soon_scan: list: %w", err)
	}
	for _, c := range due {
		if err := w.remind.Handle(ctx, command.MarkRemindedCommand{TenantID: c.TenantID(), WorkItemID: c.ID()}); err != nil {
			w.log.ErrorContext(ctx, "tasks due_soon_scan: remind",
				"err", err, "work_item_id", c.ID().String(), "tenant_id", c.TenantID().String())
		}
	}
	return nil
}
