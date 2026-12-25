package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// Reports is what the daily report handlers work over.
type Reports struct {
	Repo     dailyreport.Repository
	Policies workdayRules
	Staff    attendance.Directory
	Counts   dailyreport.CountsReader
	Now      func() time.Time
	NewID    func() dailyreport.ID
	Offset   int
}

func (r Reports) check() {
	if r.Repo == nil || r.Policies == nil || r.Staff == nil || r.Counts == nil || r.Now == nil || r.NewID == nil {
		panic("command: daily report dependencies required")
	}
}

// CreateReportHandler starts a member's report.
type CreateReportHandler struct{ r Reports }

// NewCreateReportHandler wires the handler.
func NewCreateReportHandler(r Reports) CreateReportHandler {
	r.check()
	return CreateReportHandler{r: r}
}

// CreateReportCommand starts the member's own report of a date.
type CreateReportCommand struct {
	TenantID    tenancy.ID
	Member      string
	Date        time.Time
	Notes, Plan string
}

// Handle stores a draft.
func (h CreateReportHandler) Handle(ctx context.Context, cmd CreateReportCommand) (dailyreport.ID, error) {
	policy, err := h.r.Policies.GetByID(ctx, cmd.TenantID)
	if err != nil {
		return "", fmt.Errorf("create report: policy: %w", err)
	}
	if policy.Settings().ReportMode == workdaypolicy.ReportsOff {
		return "", fmt.Errorf("create report: %w", dailyreport.ErrReportsOff)
	}
	now := h.r.Now()
	report, err := dailyreport.New(h.r.NewID(), cmd.TenantID, cmd.Member, cmd.Date, expiry.BusinessDay(now, h.r.Offset), cmd.Notes, cmd.Plan, now)
	if err != nil {
		return "", fmt.Errorf("create report: %w", err)
	}
	if err := h.r.Repo.Add(ctx, report); err != nil {
		return "", fmt.Errorf("create report: %w", err)
	}
	return report.Snapshot().ID, nil
}

// EditReportHandler rewrites a member's report.
type EditReportHandler struct{ r Reports }

// NewEditReportHandler wires the handler.
func NewEditReportHandler(r Reports) EditReportHandler {
	r.check()
	return EditReportHandler{r: r}
}

// EditReportCommand rewrites the text of the actor's own report.
type EditReportCommand struct {
	TenantID    tenancy.ID
	ID          dailyreport.ID
	Actor       string
	Notes, Plan string
}

// Handle changes an editable report; another member's is not found.
func (h EditReportHandler) Handle(ctx context.Context, cmd EditReportCommand) error {
	err := h.r.Repo.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(x *dailyreport.Report) (bool, error) {
		if x.Snapshot().Member != cmd.Actor {
			return false, dailyreport.ErrNotFound
		}
		return true, x.Edit(cmd.Notes, cmd.Plan, h.r.Now())
	})
	if err != nil {
		return fmt.Errorf("edit report: %w", err)
	}
	return nil
}

// SubmitReportHandler sends a report to the manager.
type SubmitReportHandler struct{ r Reports }

// NewSubmitReportHandler wires the handler.
func NewSubmitReportHandler(r Reports) SubmitReportHandler {
	r.check()
	return SubmitReportHandler{r: r}
}

// SubmitReportCommand sends the actor's own report to their manager.
type SubmitReportCommand struct {
	TenantID tenancy.ID
	ID       dailyreport.ID
	Actor    string
}

// Handle freezes the day's figures onto the report. They are read before the write transaction, so a
// slow read model holds no lock; unreadable figures answer [dailyreport.ErrCounts].
func (h SubmitReportHandler) Handle(ctx context.Context, cmd SubmitReportCommand) error {
	report, err := h.r.Repo.GetByID(ctx, cmd.TenantID, cmd.ID)
	if err != nil {
		return fmt.Errorf("submit report: %w", err)
	}
	snap := report.Snapshot()
	if snap.Member != cmd.Actor {
		return fmt.Errorf("submit report: %w", dailyreport.ErrNotFound)
	}
	now := h.r.Now()
	counts, err := h.r.Counts.Range(ctx, cmd.TenantID, []string{cmd.Actor}, snap.BusinessDate, snap.BusinessDate, now)
	if err != nil {
		return fmt.Errorf("submit report: %w: %w", dailyreport.ErrCounts, err)
	}
	manager, err := managerOf(ctx, h.r.Staff, cmd.TenantID, cmd.Actor)
	if err != nil {
		return fmt.Errorf("submit report: %w", err)
	}
	err = h.r.Repo.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(x *dailyreport.Report) (bool, error) {
		return true, x.Submit(counts[cmd.Actor], manager, now)
	})
	if err != nil {
		return fmt.Errorf("submit report: %w", err)
	}
	return nil
}

// DecideReportCommand approves or returns one report; the port has checked the reviewer's reach.
type DecideReportCommand struct {
	TenantID tenancy.ID
	ID       dailyreport.ID
	By       string
	Comment  string // required to return
}

// ApproveReportHandler accepts a submitted report.
type ApproveReportHandler struct{ r Reports }

// NewApproveReportHandler wires the handler.
func NewApproveReportHandler(r Reports) ApproveReportHandler {
	r.check()
	return ApproveReportHandler{r: r}
}

// Handle approves.
func (h ApproveReportHandler) Handle(ctx context.Context, cmd DecideReportCommand) error {
	return h.r.decide(ctx, cmd, (*dailyreport.Report).Approve)
}

// ReturnReportHandler sends a submitted report back.
type ReturnReportHandler struct{ r Reports }

// NewReturnReportHandler wires the handler.
func NewReturnReportHandler(r Reports) ReturnReportHandler {
	r.check()
	return ReturnReportHandler{r: r}
}

// Handle returns the report.
func (h ReturnReportHandler) Handle(ctx context.Context, cmd DecideReportCommand) error {
	return h.r.decide(ctx, cmd, (*dailyreport.Report).Return)
}

func (r Reports) decide(ctx context.Context, cmd DecideReportCommand, do func(*dailyreport.Report, string, string, time.Time) error) error {
	err := r.Repo.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(x *dailyreport.Report) (bool, error) {
		return true, do(x, cmd.By, cmd.Comment, r.Now())
	})
	if err != nil {
		return fmt.Errorf("decide report: %w", err)
	}
	return nil
}

// DueLedger records a reminder once per member and date, publishing its event with the record.
type DueLedger interface {
	AddDue(ctx context.Context, e dailyreport.DueEvent) error
}

// MemberDaysLister reads the company's stored days of a date range.
type MemberDaysLister interface {
	ListBetween(ctx context.Context, tenantID tenancy.ID, from, to time.Time) ([]*attendance.Day, error)
}

// ReportLister reads members' reports of a date range.
type ReportLister interface {
	ListBetween(ctx context.Context, tenantID tenancy.ID, members []string, from, to time.Time) ([]dailyreport.Snapshot, error)
}

// RemindReportsDueCommand reminds one company's members who have not submitted today.
type RemindReportsDueCommand struct{ TenantID tenancy.ID }

// RemindReportsDueHandler sends the daily report reminders.
type RemindReportsDueHandler struct {
	policies workdayRules
	days     MemberDaysLister
	reports  ReportLister
	ledger   DueLedger
	now      func() time.Time
	offset   int
}

// NewRemindReportsDueHandler wires the handler.
func NewRemindReportsDueHandler(policies workdayRules, days MemberDaysLister, reports ReportLister, ledger DueLedger,
	now func() time.Time, offsetMinutes int,
) RemindReportsDueHandler {
	if policies == nil || days == nil || reports == nil || ledger == nil || now == nil {
		panic("command: NewRemindReportsDueHandler dependencies required")
	}
	return RemindReportsDueHandler{policies: policies, days: days, reports: reports, ledger: ledger, now: now, offset: offsetMinutes}
}

// Handle does nothing before the due minute or unless reports are required. Who is reminded: members
// who started work today and whose report is neither filed nor decided.
func (h RemindReportsDueHandler) Handle(ctx context.Context, cmd RemindReportsDueCommand) error {
	policy, err := h.policies.GetByID(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("remind reports: policy: %w", err)
	}
	s := policy.Settings()
	now := h.now()
	today := expiry.BusinessDay(now, h.offset)
	if s.ReportMode != workdaypolicy.ReportsRequired || now.Before(s.ReportDueAt(expiry.DayStart(today, h.offset))) {
		return nil
	}
	days, err := h.days.ListBetween(ctx, cmd.TenantID, today, today)
	if err != nil {
		return fmt.Errorf("remind reports: days: %w", err)
	}
	var started []string
	for _, d := range days {
		if snap := d.Snapshot(); !snap.StartedAt.IsZero() {
			started = append(started, snap.Member)
		}
	}
	if len(started) == 0 {
		return nil
	}
	reports, err := h.reports.ListBetween(ctx, cmd.TenantID, started, today, today)
	if err != nil {
		return fmt.Errorf("remind reports: %w", err)
	}
	filed := map[string]bool{}
	for _, r := range reports {
		filed[r.Member] = r.State != dailyreport.Draft
	}
	var failed []error
	for _, member := range started {
		if !filed[member] {
			failed = append(failed, h.ledger.AddDue(ctx, dailyreport.DueEvent{TenantID: cmd.TenantID, Member: member, Date: today, At: now.UTC()}))
		}
	}
	return errors.Join(failed...)
}
