package ports

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
)

const monthLayout = "2006-01"

// registerQuery reads the sort, page and filters both registers share; the rows are narrowed to the
// caller's read scope.
func registerQuery(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID, spec *listquery.ListSpec) (query.RegisterFilter, query.RegisterSort, bool) {
	var none query.RegisterFilter
	q := r.URL.Query()
	sort, search, ok := sortQuery(w, q, tid, spec)
	if !ok {
		return none, query.RegisterSort{}, false
	}
	filter := query.RegisterFilter{Department: q.Get("department"), Designation: q.Get("designation"), Search: search}
	if filter.Members, ok = registerMembers(w, r, log, a, tid, q); !ok {
		return none, query.RegisterSort{}, false
	}
	return filter, sort, true
}

// sortQuery parses the sort, cursor, page size and name search of a member list.
func sortQuery(w http.ResponseWriter, q url.Values, tid tenancy.ID, spec *listquery.ListSpec) (query.RegisterSort, string, bool) {
	var none query.RegisterSort
	opt, err := spec.ParseSortQuery(q)
	if httpanswer.ListQueryProblem(w, err) {
		return none, "", false
	}
	cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(spec.Key, tid), opt.Sort.String(), opt.Kind)
	if httpanswer.ListQueryProblem(w, err) {
		return none, "", false
	}
	search, err := spec.PrefixQuery(q, "q", 1, 100)
	if httpanswer.ListQueryProblem(w, err) {
		return none, "", false
	}
	size, ok := httpanswer.PageSize(w, q.Get("page_size"))
	if !ok {
		return none, "", false
	}
	return query.RegisterSort{Key: opt.Sort.String(), Cursor: cursor, PageSize: size}, strings.TrimSpace(search), true
}

// registerMembers is the caller's scope, narrowed to a manager's team when asked.
func registerMembers(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID, q url.Values) ([]string, bool) {
	allowed, err := readable(r.Context(), a)
	if err != nil {
		answerError(w, r, log, "register scope", err)
		return nil, false
	}
	manager := q.Get("manager")
	if manager == "" {
		return allowed, true
	}
	manager, ok := authn.CanonicalID(manager)
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "manager must be a UUID")
		return nil, false
	}
	nodes, err := a.Queries.Team.Subtree(r.Context(), tid, manager)
	if err != nil {
		answerError(w, r, log, "register team", err)
		return nil, false
	}
	team := make([]string, 0, len(nodes))
	for _, n := range nodes {
		team = append(team, n.ID)
	}
	return only(allowed, team), true
}

// leaveCodes answers whose leave type the caller may know: their own and their leave read scope's;
// the register's other readers see only that a member is on leave.
func leaveCodes(ctx context.Context, a app.Application) (func(member, code string) string, error) {
	allowed, err := leaveReadable(ctx, a)
	if err != nil {
		return nil, err
	}
	own, _ := authn.CanonicalID(authn.ActorMembershipID(ctx))
	return func(member, code string) string {
		if allowed == nil || member == own || slices.Contains(allowed, member) {
			return code
		}
		return ""
	}, nil
}

func memberDto(m attendance.Member) RegisterMemberDto {
	return RegisterMemberDto{ID: m.ID, Name: m.Name, Designation: m.Designation, Department: m.Department}
}

func handleDayRegister(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		today := a.Queries.DayRegister.Today()
		date := today
		if raw := q.Get("date"); raw != "" {
			d, err := time.Parse(time.DateOnly, raw)
			if err != nil || d.After(today) {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "date must be a date up to today")
				return
			}
			date = d
		}
		status := attendance.Status(q.Get("status"))
		if status != "" && !slices.Contains(attendance.Statuses(), status) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "status is not a day status")
			return
		}
		filter, sort, ok := registerQuery(w, r, log, a, tid, registerSpec)
		if !ok {
			return
		}
		reg, err := a.Queries.DayRegister.Handle(r.Context(), query.DayRegisterQuery{TenantID: tid, Date: date, Filter: filter, Status: status, Sort: sort})
		if err != nil {
			answerError(w, r, log, "day register", err)
			return
		}
		code, err := leaveCodes(r.Context(), a)
		if err != nil {
			answerError(w, r, log, "register leave scope", err)
			return
		}
		out := DayRegisterResponse{
			BusinessDate: date.Format(time.DateOnly), Items: make([]DayRegisterRowDto, 0, len(reg.Page.Items)),
			HasMore: reg.Page.HasMore, NextCursor: reg.Page.NextCursor, Summary: DayRegisterSummaryDto{ByStatus: map[string]int{}},
		}
		members := make([]string, 0, len(reg.Page.Items))
		for _, row := range reg.Page.Items {
			members = append(members, row.Member.ID)
		}
		reports, err := a.Queries.Reports.States(r.Context(), tid, members, date)
		if err != nil {
			answerError(w, r, log, "register report states", err)
			return
		}
		for _, row := range reg.Page.Items {
			out.Items = append(out.Items, DayRegisterRowDto{
				ReportState: string(reports[row.Member.ID]),
				Member:      memberDto(row.Member), Status: string(row.Status), StartedAt: timeOrNil(row.Day.StartedAt),
				EndedAt: timeOrNil(row.Day.EndedAt), LateMinutes: row.Day.LateMinutes, WorkedMinutes: row.Day.WorkedMinutes,
				FirstSignInAt: timeOrNil(row.FirstSignInAt), LeaveTypeCode: code(row.Member.ID, row.LeaveTypeCode),
			})
		}
		for s, n := range reg.ByStatus {
			out.Summary.ByStatus[string(s)] = n
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func totalsDto(t query.Totals) MonthTotalsDto {
	return MonthTotalsDto{
		Present: t.Present, Late: t.Late, HalfDays: t.HalfDays, Absent: t.Absent,
		LeaveDays: float64(t.LeaveHalfDays) / 2, WorkedMinutes: t.WorkedMinutes,
	}
}

// ownMonth reports whether the month is the caller's own row only: asked for, or all they may read.
func ownMonth(w http.ResponseWriter, r *http.Request) (own, ok bool) {
	p := permission.IdentityPermissions.People.Attendance
	q := r.URL.Query()
	reader := authn.Satisfies(r.Context(), p.ReadTeam) || authn.Satisfies(r.Context(), p.ReadAll)
	switch q.Get("box") {
	case "":
		own = !reader
	case "mine":
		own = true
	case "all":
		own = !reader
	default:
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "box must be mine or all")
		return false, false
	}
	if own && (q.Get("manager") != "" || q.Get("q") != "") {
		httpanswer.WriteProblem(w, http.StatusBadRequest, listquery.CodeInvalidFilter, "one's own month takes no manager or search")
		return false, false
	}
	return own, true
}

func handleMonthRegister(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		today := a.Queries.MonthRegister.Today()
		month := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
		if raw := r.URL.Query().Get("month"); raw != "" {
			m, err := time.ParseInLocation(monthLayout, raw, time.UTC)
			if err != nil || m.After(month) {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "month must be YYYY-MM up to the current month")
				return
			}
			month = m
		}
		own, ok := ownMonth(w, r)
		if !ok {
			return
		}
		filter, sort, ok := registerQuery(w, r, log, a, tid, registerMonthSpec)
		if !ok {
			return
		}
		if own {
			member, ok := callerMember(w, r)
			if !ok {
				return
			}
			filter = query.RegisterFilter{Members: []string{member}}
		}
		reg, err := a.Queries.MonthRegister.Handle(r.Context(), query.MonthRegisterQuery{TenantID: tid, Month: month, Filter: filter, Sort: sort})
		if err != nil {
			answerError(w, r, log, "month register", err)
			return
		}
		code, err := leaveCodes(r.Context(), a)
		if err != nil {
			answerError(w, r, log, "register leave scope", err)
			return
		}
		out := MonthRegisterResponse{
			Month: month.Format(monthLayout), Items: make([]MonthRowDto, 0, len(reg.Page.Items)),
			HasMore: reg.Page.HasMore, NextCursor: reg.Page.NextCursor,
			Summary: MonthSummaryDto{MonthTotalsDto: totalsDto(reg.Summary), Holidays: reg.Holidays, WeeklyOffs: reg.WeeklyOffs},
		}
		for _, row := range reg.Page.Items {
			days := make([]MonthDayDto, 0, len(row.Days))
			for _, d := range row.Days {
				days = append(days, MonthDayDto{Date: d.Date.Format(time.DateOnly), Status: string(d.Status), LateMinutes: d.LateMinutes, LeaveTypeCode: code(row.Member.ID, d.LeaveTypeCode)})
			}
			out.Items = append(out.Items, MonthRowDto{Member: memberDto(row.Member), Days: days, MonthTotalsDto: totalsDto(row.Totals)})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
