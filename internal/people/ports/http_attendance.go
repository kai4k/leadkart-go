package ports

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
)

// callerMember is the signed-in member; a session with none is answered and refused.
func callerMember(w http.ResponseWriter, r *http.Request) (string, bool) {
	member, ok := authn.CanonicalID(authn.ActorMembershipID(r.Context()))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeMembershipRequired, "attendance belongs to a member of the company")
	}
	return member, ok
}

// reaches reports whether the caller may read the member's days: their own, or by team or company
// permission. An unresolved scope is logged and answered 500, an out-of-reach member 404.
func reaches(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, member string) bool {
	if own, ok := authn.CanonicalID(authn.ActorMembershipID(r.Context())); ok && own == member {
		return true
	}
	p := permission.IdentityPermissions.People.Attendance
	scope, err := authn.ResolveLeadScope(r.Context(), a.Queries.Team, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
	if err != nil {
		log.ErrorContext(r.Context(), "people: scope unresolved", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		return false
	}
	if !scope.Allows(member) {
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeDayNotFound, "day not found")
		return false
	}
	return true
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func dayDto(v query.DayView) AttendanceDayDto {
	return AttendanceDayDto{
		ID: v.ID, MembershipID: v.Member, BusinessDate: v.BusinessDate.Format(time.DateOnly),
		StartedAt: v.StartedAt, EndedAt: timeOrNil(v.EndedAt), Late: v.LateMinutes > 0,
		LateMinutes: v.LateMinutes, WorkedMinutes: v.WorkedMinutes, StartNote: v.StartNote, EndNote: v.EndNote,
	}
}

func readToday(ctx context.Context, a app.Application, tid tenancy.ID, member string) (TodayDto, error) {
	v, err := a.Queries.Today.Handle(ctx, query.TodayQuery{TenantID: tid, Member: member})
	if err != nil {
		return TodayDto{}, err
	}
	return TodayDto{
		BusinessDate: v.BusinessDate.Format(time.DateOnly), State: v.State,
		StartedAt: timeOrNil(v.Day.StartedAt), EndedAt: timeOrNil(v.Day.EndedAt), Late: v.Day.LateMinutes > 0,
		LateMinutes: v.Day.LateMinutes, WorkedMinutes: v.Day.WorkedMinutes, WorkStartMinute: v.WorkStartMinute,
		Holiday: v.Holiday, WeeklyOff: v.WeeklyOff,
	}, nil
}

func handleToday(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		member, ok := callerMember(w, r)
		if !ok {
			return
		}
		dto, err := readToday(r.Context(), a, tid, member)
		if err != nil {
			answerError(w, r, log, "read today", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

type dayWrite func(context.Context, command.DayCommand) error

// handleDayWrite runs a day start or end and answers with today.
func handleDayWrite(log *slog.Logger, a app.Application, what string, write dayWrite) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		member, ok := callerMember(w, r)
		var req DayNoteRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		err := write(r.Context(), command.DayCommand{TenantID: tid, Member: member, Note: req.Note})
		httpanswer.Answer(w, r, httpanswer.Mutation[TodayDto]{
			Log: log, What: "read today after write", Status: http.StatusOK, Err: err,
			MapErr:    func(w http.ResponseWriter, err error) { answerError(w, r, log, what, err) },
			Read:      func(ctx context.Context) (TodayDto, error) { return readToday(ctx, a, tid, member) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func handleStartDay(log *slog.Logger, a app.Application) http.Handler {
	return handleDayWrite(log, a, "start day", func(ctx context.Context, c command.DayCommand) error {
		return a.Commands.StartDay.Handle(ctx, c)
	})
}

func handleEndDay(log *slog.Logger, a app.Application) http.Handler {
	return handleDayWrite(log, a, "end day", func(ctx context.Context, c command.DayCommand) error {
		return a.Commands.EndDay.Handle(ctx, c)
	})
}

// The list's open ends.
var (
	firstDate = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	lastDate  = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
)

func handleListDays(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		member := q.Get("member")
		if member == "" {
			own, ok := callerMember(w, r)
			if !ok {
				return
			}
			member = own
		} else if canon, ok := authn.CanonicalID(member); ok {
			member = canon
		} else {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "member must be a UUID")
			return
		}
		dates, err := daysSpec.ParseDateRange(q, "date")
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		opt, err := daysSpec.ParseSortQuery(q)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListPeopleAttendanceDays, tid), opt.Sort.String(), opt.Kind)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok || !reaches(w, r, log, a, member) {
			return
		}
		in := query.ListDaysQuery{
			TenantID: tid, Member: member, From: firstDate, To: lastDate,
			OldestFirst: opt.Sort.String() == "date:asc", Cursor: cursor, PageSize: size,
		}
		if dates.From != nil {
			in.From = *dates.From
		}
		if dates.To != nil {
			in.To = *dates.To
		}
		page, err := a.Queries.ListDays.Handle(r.Context(), in)
		if err != nil {
			answerError(w, r, log, "list days", err)
			return
		}
		items := make([]AttendanceDayDto, 0, len(page.Items))
		for _, v := range page.Items {
			items = append(items, dayDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListAttendanceDaysResponse{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor})
	})
}

func handleGetDay(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		id, ok := authn.CanonicalID(r.PathValue("dayId"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, "dayId path parameter must be a UUID")
			return
		}
		v, err := a.Queries.GetDay.Handle(r.Context(), query.GetDayQuery{TenantID: tid, ID: attendance.ID(id)})
		if err != nil {
			answerError(w, r, log, "get day", err)
			return
		}
		if !reaches(w, r, log, a, v.Member) {
			return
		}
		dto, err := dayDetail(r.Context(), a, tid, v)
		if err != nil {
			answerError(w, r, log, "get day", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}
