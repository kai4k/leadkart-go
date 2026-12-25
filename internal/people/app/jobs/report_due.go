package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
)

// ReportTenantLister lists the companies that require daily reports.
type ReportTenantLister interface {
	ListReportRequiredTenants(ctx context.Context) ([]tenancy.ID, error)
}

// Reminder reminds one company's members.
type Reminder interface {
	Handle(ctx context.Context, cmd command.RemindReportsDueCommand) error
}

var _ Reminder = command.RemindReportsDueHandler{}

// ReportDueJob is the periodic job.
//
// river:idempotent — one reminder per member and date is recorded.
type ReportDueJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (ReportDueJob) Kind() string { return "people.report_due" }

// ReportDueWorker runs [ReportDueJob].
type ReportDueWorker struct {
	river.WorkerDefaults[ReportDueJob]
	tenants ReportTenantLister
	remind  Reminder
	log     *slog.Logger
}

// NewReportDueWorker wires the worker.
func NewReportDueWorker(tenants ReportTenantLister, remind Reminder, log *slog.Logger) *ReportDueWorker {
	if tenants == nil || remind == nil || log == nil {
		panic("jobs: NewReportDueWorker dependencies required")
	}
	return &ReportDueWorker{tenants: tenants, remind: remind, log: log}
}

// Work reminds company by company; one company's failure is logged and the next run retries it.
func (w *ReportDueWorker) Work(ctx context.Context, _ *river.Job[ReportDueJob]) error {
	tenants, err := w.tenants.ListReportRequiredTenants(ctx)
	if err != nil {
		return fmt.Errorf("report due: tenants: %w", err)
	}
	for _, tid := range tenants {
		if err := w.remind.Handle(ctx, command.RemindReportsDueCommand{TenantID: tid}); err != nil {
			w.log.ErrorContext(ctx, "people: report reminder failed", "tenant_id", tid.String(), "err", err)
		}
	}
	return nil
}

// ReportDuePeriodicJob runs every quarter hour, and at worker start.
func ReportDuePeriodicJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(15*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return ReportDueJob{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true})
}
