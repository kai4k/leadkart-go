package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// The report list sorts.
const (
	SortDateDesc      = "date:desc"
	SortDateAsc       = "date:asc"
	SortSubmittedDesc = "submitted:desc"
)

// ReportReadModel reads daily reports.
type ReportReadModel interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id dailyreport.ID) (*dailyreport.Report, error)
	List(ctx context.Context, q ListReportsQuery) (pagination.Page[dailyreport.Snapshot], error)
	// ListBetween returns the members' reports dated from..to inclusive.
	ListBetween(ctx context.Context, tenantID tenancy.ID, members []string, from, to time.Time) ([]dailyreport.Snapshot, error)
	// CountPending counts what waits for a decision, each kind over its own members; nil means everyone's.
	CountPending(ctx context.Context, tenantID tenancy.ID, leave, corrections, reports []string) (PendingDecisions, error)
}

// PendingDecisions is how much waits for a decision.
type PendingDecisions struct {
	Leave, Corrections, Reports int64
}

// ListReportsQuery is one page of reports; a nil Members means everyone's, zero From and To every date.
type ListReportsQuery struct {
	TenantID tenancy.ID
	Members  []string
	State    dailyreport.State
	From, To time.Time
	Sort     string
	Cursor   pagination.Cursor
	PageSize int
}

// ReportDetail is a report and, until it carries its frozen counts, the day's live ones.
type ReportDetail struct {
	Report            dailyreport.Snapshot
	Live              *dailyreport.Counts
	CountsUnavailable bool
}

// Reports answers the daily report reads.
type Reports struct {
	read     ReportReadModel
	policies PolicyLoader
	counts   dailyreport.CountsReader
	now      func() time.Time
	offset   int
}

// NewReports wires the handler.
func NewReports(read ReportReadModel, policies PolicyLoader, counts dailyreport.CountsReader, now func() time.Time, offsetMinutes int) Reports {
	if read == nil || policies == nil || counts == nil || now == nil {
		panic("query: NewReports dependencies required")
	}
	return Reports{read: read, policies: policies, counts: counts, now: now, offset: offsetMinutes}
}

// GetReportQuery names one report.
type GetReportQuery struct {
	TenantID tenancy.ID
	ID       dailyreport.ID
}

// States is each member's report state of one day; a member without a report has none.
func (h Reports) States(ctx context.Context, tenantID tenancy.ID, members []string, date time.Time) (map[string]dailyreport.State, error) {
	found, err := h.read.ListBetween(ctx, tenantID, members, date, date)
	if err != nil {
		return nil, err
	}
	out := make(map[string]dailyreport.State, len(found))
	for _, s := range found {
		out[s.Member] = s.State
	}
	return out, nil
}

// Get reads one report.
func (h Reports) Get(ctx context.Context, q GetReportQuery) (ReportDetail, error) {
	report, err := h.read.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return ReportDetail{}, fmt.Errorf("get daily report: %w", err)
	}
	out := ReportDetail{Report: report.Snapshot()}
	if out.Report.Counts == nil {
		out.Live, out.CountsUnavailable = h.live(ctx, q.TenantID, out.Report.Member, out.Report.BusinessDate)
	}
	return out, nil
}

// List reads a page of reports.
func (h Reports) List(ctx context.Context, q ListReportsQuery) (pagination.Page[dailyreport.Snapshot], error) {
	page, err := h.read.List(ctx, q)
	if err != nil {
		return page, fmt.Errorf("list daily reports: %w", err)
	}
	return page, nil
}

// Pending counts what waits for these deciders.
func (h Reports) Pending(ctx context.Context, tenantID tenancy.ID, d Deciders) (PendingDecisions, error) {
	got, err := h.read.CountPending(ctx, tenantID, d.Leave, d.Corrections, d.Reports)
	if err != nil {
		return got, fmt.Errorf("pending decisions: %w", err)
	}
	return got, nil
}

// ReportTodayQuery asks for a member's report of the current business day.
type ReportTodayQuery struct {
	TenantID tenancy.ID
	Member   string
}

// ReportToday is the member's business day as the report sees it.
type ReportToday struct {
	BusinessDate      time.Time
	Mode              workdaypolicy.ReportMode
	DueAt             time.Time // zero while reports are off
	Report            *dailyreport.Snapshot
	Counts            *dailyreport.Counts
	CountsUnavailable bool
}

// Today answers the current day; no report is offered while reports are off.
func (h Reports) Today(ctx context.Context, q ReportTodayQuery) (ReportToday, error) {
	policy, err := h.policies.GetByID(ctx, q.TenantID)
	if err != nil {
		return ReportToday{}, fmt.Errorf("today report: policy: %w", err)
	}
	s := policy.Settings()
	out := ReportToday{BusinessDate: expiry.BusinessDay(h.now(), h.offset), Mode: s.ReportMode}
	out.Counts, out.CountsUnavailable = h.live(ctx, q.TenantID, q.Member, out.BusinessDate)
	if s.ReportMode == workdaypolicy.ReportsOff {
		return out, nil
	}
	out.DueAt = s.ReportDueAt(expiry.DayStart(out.BusinessDate, h.offset))
	reports, err := h.read.ListBetween(ctx, q.TenantID, []string{q.Member}, out.BusinessDate, out.BusinessDate)
	if err != nil {
		return ReportToday{}, fmt.Errorf("today report: %w", err)
	}
	if len(reports) > 0 {
		out.Report = &reports[0]
	}
	return out, nil
}

// live reads a day's counts; a failure leaves the page usable without them.
func (h Reports) live(ctx context.Context, tenantID tenancy.ID, member string, date time.Time) (*dailyreport.Counts, bool) {
	counts, err := h.counts.Range(ctx, tenantID, []string{member}, date, date, h.now())
	if err != nil {
		return nil, true
	}
	return new(counts[member]), false
}
