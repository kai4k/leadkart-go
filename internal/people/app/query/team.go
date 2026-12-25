package query

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
)

// TaskCount is one member's tasks.
type TaskCount struct {
	Open, Overdue, InReview int
}

// TaskCounts reads the task figures of the team page and Home.
type TaskCounts interface {
	ByAssignee(ctx context.Context, tenantID tenancy.ID, members []string) (map[string]TaskCount, error)
	ToReview(ctx context.Context, tenantID tenancy.ID, reviewer string) (int64, error)
}

// Deciders are the members whose pending items the caller may decide, per kind; nil means everyone,
// empty nobody.
type Deciders struct {
	Leave, Corrections, Reports []string
}

// TeamTodayQuery is a team's day; a nil Members means everyone.
type TeamTodayQuery struct {
	TenantID   tenancy.ID
	Self       string
	Date       time.Time // zero for today
	Members    []string
	Status     attendance.Status
	Department string
	Search     string
	Sort       RegisterSort
	Deciders   Deciders
}

// TeamRow is one member's day.
type TeamRow struct {
	Member      attendance.Member
	Status      attendance.Status
	Day         DayView // zero when not started
	ReportState dailyreport.State
	Counts      *dailyreport.Counts
	Tasks       TaskCount
}

// TeamSummary counts everyone the filters keep, before the status filter.
type TeamSummary struct {
	Working, NotStarted, OnLeave, Late, Absent int
	Pending                                    PendingDecisions
	TasksToReview                              int64
}

// TeamToday is the team page.
type TeamToday struct {
	Date              time.Time
	Summary           TeamSummary
	Page              pagination.Page[TeamRow]
	CountsUnavailable bool
}

// TeamTodayHandler reads a team's day.
type TeamTodayHandler struct {
	registerSource
	reports ReportReadModel
	counts  dailyreport.CountsReader
	tasks   TaskCounts
}

// NewTeamTodayHandler wires the handler.
func NewTeamTodayHandler(days RangeLister, policies PolicyLoader, holidays HolidayLoader, directory attendance.Directory,
	leaves LeaveReadModel, types LeaveTypeLoader, reports ReportReadModel, counts dailyreport.CountsReader, tasks TaskCounts,
	now func() time.Time, offsetMinutes int,
) TeamTodayHandler {
	if reports == nil || counts == nil || tasks == nil {
		panic("query: NewTeamTodayHandler dependencies required")
	}
	return TeamTodayHandler{
		registerSource: newRegisterSource(days, policies, holidays, directory, leaves, types, now, offsetMinutes),
		reports:        reports, counts: counts, tasks: tasks,
	}
}

// Handle answers the day.
func (h TeamTodayHandler) Handle(ctx context.Context, q TeamTodayQuery) (TeamToday, error) {
	date := q.Date
	if date.IsZero() {
		date = h.Today()
	}
	out := TeamToday{Date: date}
	sheet, err := h.load(ctx, q.TenantID, RegisterFilter{Members: q.Members, Department: q.Department, Search: q.Search}, date, date)
	if err != nil {
		return out, fmt.Errorf("team today: %w", err)
	}
	var rows []TeamRow
	var ids []string
	for _, m := range sheet.members {
		status, day, _ := sheet.status(m, date)
		if status == attendance.StatusNotJoined || status == attendance.StatusLeft {
			continue
		}
		out.Summary.add(status, day)
		if q.Status == "" || status == q.Status {
			rows, ids = append(rows, TeamRow{Member: m, Status: status, Day: day}), append(ids, m.ID)
		}
	}
	// Sorting by a count needs everyone's; otherwise only the page's members are read.
	byCount := q.Sort.Key == "calls:desc" || q.Sort.Key == "overdue:desc"
	if byCount {
		out.CountsUnavailable = h.addCounts(ctx, q.TenantID, rows, ids, date)
		if out.CountsUnavailable {
			q.Sort.Key, q.Sort.Cursor = "name:asc", pagination.Cursor{}
		}
	}
	out.Page, err = pageInMemory(rows, q.Sort, pagination.BindTenant(pagination.ListPeopleTeamToday, q.TenantID), teamSortKey(q.Sort.Key))
	if err != nil {
		return out, fmt.Errorf("team today: %w", err)
	}
	if err := h.decorate(ctx, q, date, &out, byCount); err != nil {
		return out, fmt.Errorf("team today: %w", err)
	}
	return out, nil
}

// addCounts fills the rows' counts and reports whether they could not be read.
func (h TeamTodayHandler) addCounts(ctx context.Context, tenantID tenancy.ID, rows []TeamRow, ids []string, date time.Time) bool {
	if len(rows) == 0 {
		return false
	}
	counts, err := h.counts.Range(ctx, tenantID, ids, date, date, h.now())
	if err != nil {
		return true
	}
	for i := range rows {
		rows[i].Counts = new(counts[rows[i].Member.ID])
	}
	return false
}

// decorate adds the page's report states, counts and tasks, and what waits for the caller.
func (h TeamTodayHandler) decorate(ctx context.Context, q TeamTodayQuery, date time.Time, out *TeamToday, counted bool) error {
	rows := out.Page.Items
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.Member.ID
	}
	if !counted {
		out.CountsUnavailable = h.addCounts(ctx, q.TenantID, rows, ids, date)
	}
	if len(ids) > 0 {
		reports, err := h.reports.ListBetween(ctx, q.TenantID, ids, date, date)
		if err != nil {
			return fmt.Errorf("reports: %w", err)
		}
		tasks, err := h.tasks.ByAssignee(ctx, q.TenantID, ids)
		if err != nil {
			return fmt.Errorf("tasks: %w", err)
		}
		for i := range rows {
			rows[i].Tasks = tasks[rows[i].Member.ID]
			if n := slices.IndexFunc(reports, func(r dailyreport.Snapshot) bool { return r.Member == rows[i].Member.ID }); n >= 0 {
				rows[i].ReportState = reports[n].State
			}
		}
	}
	d := q.Deciders
	pending, err := h.reports.CountPending(ctx, q.TenantID, d.Leave, d.Corrections, d.Reports)
	if err != nil {
		return fmt.Errorf("pending: %w", err)
	}
	out.Summary.Pending = pending
	out.Summary.TasksToReview, err = h.tasks.ToReview(ctx, q.TenantID, q.Self)
	if err != nil {
		return fmt.Errorf("tasks to review: %w", err)
	}
	return nil
}

// add counts one member's day.
func (s *TeamSummary) add(status attendance.Status, day DayView) {
	switch {
	case status == attendance.StatusNotStarted:
		s.NotStarted++
	case status == attendance.StatusOnLeave || status == attendance.StatusHalfDayLeave:
		s.OnLeave++
	case status == attendance.StatusAbsent:
		s.Absent++
	case !day.StartedAt.IsZero() && day.EndedAt.IsZero():
		s.Working++
	}
	if day.LateMinutes > 0 {
		s.Late++
	}
}

// teamSortKey is the keyset position of a row under the requested sort.
func teamSortKey(sortKey string) func(TeamRow) (int64, string, string) {
	return func(r TeamRow) (int64, string, string) {
		switch sortKey {
		case "started:asc":
			if r.Day.StartedAt.IsZero() {
				return int64(^uint64(0) >> 1), "", r.Member.ID // not started sorts last
			}
			return r.Day.StartedAt.UnixMicro(), "", r.Member.ID
		case "calls:desc":
			return r.Counts.Calls, "", r.Member.ID
		case "overdue:desc":
			return r.Counts.OpenOverdueFollowUps, "", r.Member.ID
		}
		return 0, strings.ToLower(r.Member.Name), r.Member.ID
	}
}
