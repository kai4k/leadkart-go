package ports

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
)

// Deciders are the members whose pending items the caller may decide, per kind; never the caller.
func Deciders(ctx context.Context, a app.Application, tid tenancy.ID) (query.Deciders, error) {
	p := permission.IdentityPermissions.People
	_, everyone, err := memberNames(ctx, a, tid)
	if err != nil {
		return query.Deciders{}, err
	}
	var out query.Deciders
	if out.Corrections, err = covered(ctx, a, tid, everyone); err != nil {
		return out, err
	}
	if out.Leave, err = coveredBy(ctx, a, tid, everyone, authn.ReachPerms{Company: p.Leave.ApproveAll, Team: p.Leave.Approve}); err != nil {
		return out, err
	}
	out.Reports, err = reportReviewable(ctx, a, tid, everyone)
	return out, err
}

func handleTeamToday(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		var date time.Time
		if raw := q.Get("date"); raw != "" {
			var err error
			if date, err = time.Parse(time.DateOnly, raw); err != nil || date.After(a.Queries.DayRegister.Today()) {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "date must be a date up to today")
				return
			}
		}
		status := attendance.Status(q.Get("status"))
		if status != "" && !slices.Contains(attendance.Statuses(), status) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "status is not a day status")
			return
		}
		filter, sort, ok := registerQuery(w, r, log, a, tid, teamTodaySpec)
		if !ok {
			return
		}
		mine, err := Deciders(r.Context(), a, tid)
		if err != nil {
			answerError(w, r, log, "team today", err)
			return
		}
		self, _ := authn.CanonicalID(authn.ActorMembershipID(r.Context()))
		team, err := a.Queries.TeamToday.Handle(r.Context(), query.TeamTodayQuery{
			TenantID: tid, Self: self, Date: date, Members: filter.Members, Status: status,
			Department: filter.Department, Search: filter.Search, Sort: sort, Deciders: mine,
		})
		if err != nil {
			answerError(w, r, log, "team today", err)
			return
		}
		s := team.Summary
		out := TeamTodayResponse{
			Date: team.Date.Format(time.DateOnly), Items: make([]TeamRowDto, 0, len(team.Page.Items)),
			HasMore: team.Page.HasMore, NextCursor: team.Page.NextCursor, CountsUnavailable: team.CountsUnavailable,
			Summary: TeamSummaryDto{
				Working: s.Working, NotStarted: s.NotStarted, OnLeave: s.OnLeave, Late: s.Late, Absent: s.Absent,
				ReportsToReview: s.Pending.Reports, LeaveToDecide: s.Pending.Leave,
				CorrectionsToDecide: s.Pending.Corrections, TasksToReview: s.TasksToReview,
			},
		}
		for _, row := range team.Page.Items {
			out.Items = append(out.Items, TeamRowDto{
				Member: memberDto(row.Member), Status: string(row.Status), StartedAt: timeOrNil(row.Day.StartedAt),
				EndedAt: timeOrNil(row.Day.EndedAt), WorkedMinutes: row.Day.WorkedMinutes,
				ReportState: string(row.ReportState), Counts: row.Counts, Tasks: TeamTasksDto(row.Tasks),
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
