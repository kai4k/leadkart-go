package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
	"github.com/leadkart/leadkart-go/internal/people/domain/perfreview"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// SortPeriodDesc is the review list sort: newest month first.
const SortPeriodDesc = "period:desc"

// ReviewStateNone is a board row whose member has no review for the month.
const ReviewStateNone = "none"

// ReviewReadModel reads monthly reviews.
type ReviewReadModel interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id perfreview.ID) (*perfreview.Review, error)
	List(ctx context.Context, q ListReviewsQuery) (pagination.Page[perfreview.Snapshot], error)
	// ListMonth returns the members' reviews of one month.
	ListMonth(ctx context.Context, tenantID tenancy.ID, members []string, month time.Time) ([]perfreview.Snapshot, error)
}

// ListReviewsQuery is one page of reviews; a nil Members means everyone's, a zero Month every month.
type ListReviewsQuery struct {
	TenantID tenancy.ID
	Members  []string
	Viewer   string // drafts show only to their reviewer
	State    perfreview.State
	Month    time.Time
	Cursor   pagination.Cursor
	PageSize int
}

// GetReviewQuery names one review.
type GetReviewQuery struct {
	TenantID tenancy.ID
	ID       perfreview.ID
}

// Reviews answers the monthly review reads and the month summary.
type Reviews struct {
	read     ReviewReadModel
	staff    attendance.Directory
	register MonthRegisterHandler
	reports  ReportReadModel
	policies PolicyLoader
	counts   dailyreport.CountsReader
	now      func() time.Time
	offset   int
}

// NewReviews wires the handler.
func NewReviews(read ReviewReadModel, staff attendance.Directory, register MonthRegisterHandler, reports ReportReadModel,
	policies PolicyLoader, counts dailyreport.CountsReader, now func() time.Time, offsetMinutes int,
) Reviews {
	if read == nil || staff == nil || reports == nil || policies == nil || counts == nil || now == nil {
		panic("query: NewReviews dependencies required")
	}
	return Reviews{read: read, staff: staff, register: register, reports: reports, policies: policies, counts: counts, now: now, offset: offsetMinutes}
}

// Get reads one review.
func (h Reviews) Get(ctx context.Context, q GetReviewQuery) (perfreview.Snapshot, error) {
	review, err := h.read.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return perfreview.Snapshot{}, fmt.Errorf("get review: %w", err)
	}
	return review.Snapshot(), nil
}

// List reads a page of reviews.
func (h Reviews) List(ctx context.Context, q ListReviewsQuery) (pagination.Page[perfreview.Snapshot], error) {
	page, err := h.read.List(ctx, q)
	if err != nil {
		return page, fmt.Errorf("list reviews: %w", err)
	}
	return page, nil
}

// ReviewBoardQuery is who has, and has not, been reviewed for a month; a nil Members means everyone.
type ReviewBoardQuery struct {
	TenantID   tenancy.ID
	Month      time.Time
	Members    []string
	Self       string // left off: nobody reviews their own month
	State      string // empty, ReviewStateNone or a review state
	Department string
	Search     string
	Sort       RegisterSort
}

// BoardRow is one member and their review of the month, if any.
type BoardRow struct {
	Member attendance.Member
	Review *perfreview.Snapshot
}

// State is the row's review state.
func (r BoardRow) State() string {
	if r.Review == nil {
		return ReviewStateNone
	}
	return string(r.Review.State)
}

var boardStates = []string{ReviewStateNone, string(perfreview.Draft), string(perfreview.Shared), string(perfreview.Acknowledged)}

// Board answers a month's review board. Someone not employed in the month shows only if reviewed.
func (h Reviews) Board(ctx context.Context, q ReviewBoardQuery) (pagination.Page[BoardRow], error) {
	var empty pagination.Page[BoardRow]
	all, err := h.staff.Members(ctx, q.TenantID)
	if err != nil {
		return empty, fmt.Errorf("review board: members: %w", err)
	}
	filter := RegisterFilter{Members: q.Members, Department: q.Department, Search: q.Search}
	var members []attendance.Member
	var ids []string
	for _, m := range all {
		if m.ID != q.Self && filter.keeps(m) {
			members, ids = append(members, m), append(ids, m.ID)
		}
	}
	if len(members) > MaxRegisterMembers {
		return empty, ErrTooManyMembers
	}
	reviews := map[string]perfreview.Snapshot{}
	if len(ids) > 0 {
		list, err := h.read.ListMonth(ctx, q.TenantID, ids, q.Month)
		if err != nil {
			return empty, fmt.Errorf("review board: %w", err)
		}
		for _, r := range list {
			reviews[r.Member] = r
		}
	}
	last := q.Month.AddDate(0, 1, -1)
	var rows []BoardRow
	for _, m := range members {
		row := BoardRow{Member: m}
		if r, ok := reviews[m.ID]; ok {
			row.Review = &r
		} else if expiry.BusinessDay(m.JoinedAt, h.offset).After(last) || m.JoinedOn.After(last) ||
			!m.LeftAt.IsZero() && expiry.BusinessDay(m.LeftAt, h.offset).Before(q.Month) {
			continue
		}
		if q.State == "" || q.State == row.State() {
			rows = append(rows, row)
		}
	}
	return pageInMemory(rows, q.Sort, pagination.BindTenant(pagination.ListPeopleReviewBoard, q.TenantID), func(r BoardRow) (int64, string, string) {
		if q.Sort.Key == "state:asc" {
			return int64(slices.Index(boardStates, r.State())), "", r.Member.ID
		}
		return 0, strings.ToLower(r.Member.Name), r.Member.ID
	})
}

// MonthSummaryQuery asks for one member's month; Month is its first day.
type MonthSummaryQuery struct {
	TenantID tenancy.ID
	Member   string
	Month    time.Time
}

// ReportTally counts a month's reports; Missing are worked days that expected one and have none.
type ReportTally struct {
	Submitted, Approved, Returned, Missing int
}

// MonthSummary is the figures a review is written from.
type MonthSummary struct {
	Month             time.Time
	Attendance        Totals
	Reports           ReportTally
	Counts            *dailyreport.Counts
	CountsUnavailable bool
}

// tallyReports counts the reports by state and names the days that were filed.
func tallyReports(reports []dailyreport.Snapshot) (ReportTally, map[string]bool) {
	var t ReportTally
	filed := map[string]bool{}
	for _, r := range reports {
		switch r.State {
		case dailyreport.Submitted:
			t.Submitted++
		case dailyreport.Approved:
			t.Approved++
		case dailyreport.Returned:
			t.Returned++
			continue
		case dailyreport.Draft, dailyreport.AnyState:
			continue
		}
		filed[r.BusinessDate.Format(time.DateOnly)] = true
	}
	return t, filed
}

// missingReports counts the worked days before today that have no filed report.
func missingReports(rows []MonthRow, today time.Time, filed map[string]bool) (missing int) {
	for _, row := range rows {
		for _, d := range row.Days {
			worked := d.Status == attendance.StatusPresent || d.Status == attendance.StatusLate || d.Status == attendance.StatusHalfDay
			if worked && d.Date.Before(today) && !filed[d.Date.Format(time.DateOnly)] {
				missing++
			}
		}
	}
	return missing
}

// Month answers the summary.
func (h Reviews) Month(ctx context.Context, q MonthSummaryQuery) (MonthSummary, error) {
	month, err := h.register.Handle(ctx, MonthRegisterQuery{
		TenantID: q.TenantID, Month: q.Month,
		Filter: RegisterFilter{Members: []string{q.Member}}, Sort: RegisterSort{Key: "name:asc", PageSize: 1},
	})
	if err != nil {
		return MonthSummary{}, fmt.Errorf("month summary: %w", err)
	}
	out := MonthSummary{Month: q.Month, Attendance: month.Summary}
	last := q.Month.AddDate(0, 1, -1)
	reports, err := h.reports.ListBetween(ctx, q.TenantID, []string{q.Member}, q.Month, last)
	if err != nil {
		return MonthSummary{}, fmt.Errorf("month summary: reports: %w", err)
	}
	tally, filed := tallyReports(reports)
	out.Reports = tally
	policy, err := h.policies.GetByID(ctx, q.TenantID)
	if err != nil {
		return MonthSummary{}, fmt.Errorf("month summary: policy: %w", err)
	}
	today := expiry.BusinessDay(h.now(), h.offset)
	if policy.Settings().ReportMode != workdaypolicy.ReportsOff {
		out.Reports.Missing = missingReports(month.Page.Items, today, filed)
	}
	if today.Before(q.Month) {
		out.Counts = &dailyreport.Counts{}
		return out, nil
	}
	if today.Before(last) {
		last = today
	}
	counts, err := h.counts.Range(ctx, q.TenantID, []string{q.Member}, q.Month, last, h.now())
	switch {
	case errors.Is(err, context.Canceled):
		return MonthSummary{}, fmt.Errorf("month summary: %w", err)
	case err != nil:
		out.CountsUnavailable = true
	default:
		out.Counts = new(counts[q.Member])
	}
	return out, nil
}
