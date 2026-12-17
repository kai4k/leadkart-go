package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ReminderDueScanInterval is how often the due scan runs: every minute, so a notice is at most a minute after its
// lead window opens.
const ReminderDueScanInterval = time.Minute

// ReminderDueScanLimit caps the candidates one batch pulls (the earliest first).
const ReminderDueScanLimit = 500

// ReminderDueScanMaxBatches bounds the batches one run drains; what is left waits for the next run a minute later.
const ReminderDueScanMaxBatches = 20

// DueCandidate is one pending reminder whose due notice is not yet raised.
type DueCandidate struct {
	TenantID   tenant.ID
	ReminderID reminder.ID
}

// DueScanner lists the due candidates across companies (platform scope), earliest due first. It only lists: it
// takes no lock and claims nothing.
type DueScanner interface {
	DueReminders(ctx context.Context, cutoff time.Time, limit int) ([]DueCandidate, error)
}

// ReminderDueScanJob is the [river.JobArgs] of the periodic due scan; empty, one run handles the whole scan.
type ReminderDueScanJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (ReminderDueScanJob) Kind() string { return "crm.reminder_due_scan" }

// ReminderDueScanWorker raises a reminder's due notice once. The scan lists candidates; the once-only guarantee is
// [reminder.Reminder.MarkDueNotified] under the repository's UpdateByID row lock: of two runners over the same
// candidates, the second sees the notice raised and raises nothing.
type ReminderDueScanWorker struct {
	river.WorkerDefaults[ReminderDueScanJob]
	scanner   DueScanner
	reminders reminder.Repository
	log       *slog.Logger
	now       func() time.Time
}

// NewReminderDueScanWorker wires the worker. All args required.
func NewReminderDueScanWorker(scanner DueScanner, reminders reminder.Repository, log *slog.Logger, now func() time.Time) *ReminderDueScanWorker {
	if scanner == nil || reminders == nil || log == nil || now == nil {
		panic("jobs: NewReminderDueScanWorker scanner, reminders, log and now required")
	}
	return &ReminderDueScanWorker{scanner: scanner, reminders: reminders, log: log, now: now}
}

// Work drains the candidates due within the notice lead in batches of [ReminderDueScanLimit], raising each one's
// notice in its own company transaction, until a short batch (nothing more is due), a batch that raised nothing
// (the same candidates would come back), [ReminderDueScanMaxBatches] or a cancelled context. A reminder that fails
// is left for the next run (its notice is not yet marked); the failures of a batch are counted and logged once, not
// once per candidate. The scan query's own failure is the job's.
func (w *ReminderDueScanWorker) Work(ctx context.Context, _ *river.Job[ReminderDueScanJob]) error {
	now := w.now()
	raised, failed := 0, 0
	var firstErr error
	for range ReminderDueScanMaxBatches {
		if ctx.Err() != nil {
			break
		}
		candidates, err := w.scanner.DueReminders(ctx, now.Add(reminder.DueNoticeLead), ReminderDueScanLimit)
		if err != nil {
			if raised > 0 {
				break // the notices raised stand; the next run takes the rest
			}
			return fmt.Errorf("crm reminder due scan: %w", err)
		}
		batchRaised := 0
		for _, c := range candidates {
			if ctx.Err() != nil {
				break
			}
			marked := false
			err := w.reminders.UpdateByID(ctx, c.TenantID, c.ReminderID, func(r *reminder.Reminder) (bool, error) {
				marked = r.MarkDueNotified(now)
				return marked, nil
			})
			switch {
			case errors.Is(err, reminder.ErrNotFound):
				continue
			case err != nil:
				if ctx.Err() == nil {
					failed++
					if firstErr == nil {
						firstErr = err
					}
				}
				continue
			}
			if marked {
				batchRaised++
			}
		}
		raised += batchRaised
		if len(candidates) < ReminderDueScanLimit || batchRaised == 0 {
			break
		}
	}
	if failed > 0 {
		w.log.ErrorContext(ctx, "crm reminder due scan: reminders were skipped", "skipped", failed, "first_err", firstErr)
	}
	if raised > 0 {
		w.log.InfoContext(ctx, "crm reminder due scan: due notices raised", "reminders", raised)
	}
	return nil
}
