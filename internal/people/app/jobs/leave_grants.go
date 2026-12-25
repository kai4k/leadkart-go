// Package jobs holds the People river workers (ADR 0010): the daily leave grant.
package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
)

// TenantLister lists the companies with a leave type that is granted yearly.
type TenantLister interface {
	TenantsGrantingLeave(ctx context.Context) ([]tenancy.ID, error)
}

// Granter brings members' leave accounts up to date.
type Granter interface {
	Handle(ctx context.Context, cmd command.GrantLeaveCommand) error
}

var _ Granter = command.GrantLeaveHandler{}

// LeaveGrantJob is the periodic job.
//
// river:idempotent — a type is credited once per kind, member and leave year.
type LeaveGrantJob struct{}

// Kind returns the river-stable job kind. Never rename.
func (LeaveGrantJob) Kind() string { return "people.leave_grants" }

// LeaveGrantWorker runs [LeaveGrantJob].
type LeaveGrantWorker struct {
	river.WorkerDefaults[LeaveGrantJob]
	tenants TenantLister
	staff   attendance.Directory
	grant   Granter
	log     *slog.Logger
}

// NewLeaveGrantWorker wires the worker.
func NewLeaveGrantWorker(tenants TenantLister, staff attendance.Directory, grant Granter, log *slog.Logger) *LeaveGrantWorker {
	if tenants == nil || staff == nil || grant == nil || log == nil {
		panic("jobs: NewLeaveGrantWorker dependencies required")
	}
	return &LeaveGrantWorker{tenants: tenants, staff: staff, grant: grant, log: log}
}

// Timeout covers the sweep over every company.
func (*LeaveGrantWorker) Timeout(*river.Job[LeaveGrantJob]) time.Duration { return 30 * time.Minute }

// Work grants company by company; one company's failure is logged and the next run retries it.
func (w *LeaveGrantWorker) Work(ctx context.Context, _ *river.Job[LeaveGrantJob]) error {
	tenants, err := w.tenants.TenantsGrantingLeave(ctx)
	if err != nil {
		return fmt.Errorf("leave grants: tenants: %w", err)
	}
	for _, tid := range tenants {
		if err := w.one(ctx, tid); err != nil {
			w.log.ErrorContext(ctx, "people: leave grant failed", "tenant_id", tid.String(), "err", err)
		}
	}
	return nil
}

func (w *LeaveGrantWorker) one(ctx context.Context, tid tenancy.ID) error {
	members, err := w.staff.Members(ctx, tid)
	if err != nil {
		return fmt.Errorf("members: %w", err)
	}
	here := map[string]time.Time{}
	for _, m := range members {
		if m.LeftAt.IsZero() {
			here[m.ID] = m.JoinedAt
		}
	}
	return w.grant.Handle(ctx, command.GrantLeaveCommand{TenantID: tid, Members: here})
}

// LeaveGrantPeriodicJob runs daily at 00:30 business time, and at worker start.
func LeaveGrantPeriodicJob() *river.PeriodicJob {
	return river.NewPeriodicJob(dailySchedule{}, func() (river.JobArgs, *river.InsertOpts) { return LeaveGrantJob{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true})
}

type dailySchedule struct{}

// Next returns the next 00:30 business-day time after t.
func (dailySchedule) Next(t time.Time) time.Time {
	l := t.In(time.FixedZone("business", commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes*60))
	next := time.Date(l.Year(), l.Month(), l.Day(), 0, 30, 0, 0, l.Location())
	if !next.After(l) {
		next = next.AddDate(0, 0, 1)
	}
	return next.UTC()
}
