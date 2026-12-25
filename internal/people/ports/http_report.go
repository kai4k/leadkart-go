package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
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
	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
)

func addReportRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	p := permission.IdentityPermissions.People.Reports
	// Own reports need no permission; the handlers narrow everyone else's by scope.
	// Outside an operator scope: an ungated read may not honour X-Tenant-Id.
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)
	submit := authn.RequirePermission(verifier, stampValidator, p.Submit)
	review := authn.RequirePermission(verifier, stampValidator, p.Review)
	mux.Handle("GET /api/v1/people/daily-reports/today", authn.RejectTenantScope(signedIn(handleReportToday(log, a))))
	mux.Handle("GET /api/v1/people/daily-reports", authn.RejectTenantScope(signedIn(handleListReports(log, a))))
	mux.Handle("GET /api/v1/people/daily-reports/{dailyReportId}", authn.RejectTenantScope(signedIn(handleGetReport(log, a))))
	mux.Handle("POST /api/v1/people/daily-reports", submit(handleCreateReport(log, a)))
	mux.Handle("PATCH /api/v1/people/daily-reports/{dailyReportId}", submit(handleEditReport(log, a)))
	mux.Handle("POST /api/v1/people/daily-reports/{dailyReportId}/submit", submit(handleSubmitReport(log, a)))
	mux.Handle("POST /api/v1/people/daily-reports/{dailyReportId}/approve", review(handleDecideReport(log, a, "approve report",
		func(ctx context.Context, c command.DecideReportCommand) error {
			return a.Commands.ApproveReport.Handle(ctx, c)
		})))
	mux.Handle("POST /api/v1/people/daily-reports/{dailyReportId}/return", review(handleDecideReport(log, a, "return report",
		func(ctx context.Context, c command.DecideReportCommand) error {
			return a.Commands.ReturnReport.Handle(ctx, c)
		})))
}

func answerReportError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, dailyreport.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeDailyReportNotFound, "daily report not found")
	case errors.Is(err, dailyreport.ErrExists):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeReportExists, "this day already has a report")
	case errors.Is(err, dailyreport.ErrNotEditable):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeReportNotEditable, "a submitted or approved report cannot be changed")
	case errors.Is(err, dailyreport.ErrNotSubmitted):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeReportNotSubmitted, "only a submitted report can be decided")
	case errors.Is(err, dailyreport.ErrDateOutOfRange):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeReportDateOutOfRange, "the date cannot be reported")
	case errors.Is(err, dailyreport.ErrReportsOff):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeReportsOff, "daily reports are switched off")
	case errors.Is(err, dailyreport.ErrSelfDecision):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeSelfDecision, "nobody decides their own report")
	case errors.Is(err, dailyreport.ErrNotes):
		writeFieldError(w, "notes", "invalid")
	case errors.Is(err, dailyreport.ErrPlan):
		writeFieldError(w, "plan", "invalid")
	case errors.Is(err, dailyreport.ErrComment):
		writeFieldError(w, "comment", "invalid")
	case errors.Is(err, dailyreport.ErrCounts):
		w.Header().Set("Retry-After", "5")
		httpanswer.WriteProblem(w, http.StatusServiceUnavailable, ErrCodeCountsUnavailable, "the day's figures could not be read; try again")
	default:
		return false
	}
	return true
}

func reportScope(ctx context.Context, a app.Application) ([]string, error) {
	p := permission.IdentityPermissions.People.Reports
	return scoped(ctx, a, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
}

// reportBox is whose reports the box lists; it answers the refusal itself and reports false then.
func reportBox(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID, box string, everyone []string) ([]string, bool) {
	var members []string
	var err error
	switch box {
	case "", "mine":
		own, ok := callerMember(w, r)
		return []string{own}, ok
	case "all":
		members, err = reportScope(r.Context(), a)
	case "to_review":
		members, err = reportReviewable(r.Context(), a, tid, everyone)
	default:
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "box must be mine, all or to_review")
		return nil, false
	}
	if err != nil {
		answerError(w, r, log, "list daily reports", err)
		return nil, false
	}
	return members, true
}

func reportReviewable(ctx context.Context, a app.Application, tid tenancy.ID, members []string) ([]string, error) {
	p := permission.IdentityPermissions.People.Reports
	return coveredBy(ctx, a, tid, members, authn.ReachPerms{Company: p.ReadAll, Team: p.Review})
}

func reportID(w http.ResponseWriter, r *http.Request) (dailyreport.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("dailyReportId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, "dailyReportId path parameter must be a UUID")
	}
	return dailyreport.ID(id), ok
}

func reportDto(s dailyreport.Snapshot, names map[string]string) DailyReportDto {
	reviews := make([]ReportDecisionDto, 0, len(s.Reviews))
	for _, v := range s.Reviews {
		reviews = append(reviews, ReportDecisionDto{Outcome: string(v.Outcome), Comment: v.Comment, By: v.By, ByName: names[v.By], At: v.At})
	}
	return DailyReportDto{
		ID: string(s.ID), MembershipID: s.Member, MemberName: names[s.Member], BusinessDate: s.BusinessDate.Format(time.DateOnly),
		Notes: s.Notes, Plan: s.Plan, State: string(s.State), SubmittedAt: timeOrNil(s.SubmittedAt), Counts: s.Counts,
		Reviews: reviews, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}
}

func readReport(ctx context.Context, a app.Application, tid tenancy.ID, id dailyreport.ID) (DailyReportDto, error) {
	d, err := a.Queries.Reports.Get(ctx, query.GetReportQuery{TenantID: tid, ID: id})
	if err != nil {
		return DailyReportDto{}, err
	}
	names, _, err := memberNames(ctx, a, tid)
	if err != nil {
		return DailyReportDto{}, err
	}
	out := reportDto(d.Report, names)
	if out.Counts == nil {
		out.Counts, out.CountsUnavailable = d.Live, d.CountsUnavailable
	}
	return out, nil
}

func answerReport(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID, id dailyreport.ID, what string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[DailyReportDto]{
		Log: log, What: "read daily report after write", Status: http.StatusOK, Err: err,
		MapErr:    func(w http.ResponseWriter, err error) { answerError(w, r, log, what, err) },
		Read:      func(ctx context.Context) (DailyReportDto, error) { return readReport(ctx, a, tid, id) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

func handleGetReport(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		id, ok := reportID(w, r)
		if !ok {
			return
		}
		dto, err := readReport(r.Context(), a, tid, id)
		if err == nil {
			err = mayReadReport(r.Context(), a, tid, dto.MembershipID)
		}
		if err != nil {
			answerError(w, r, log, "get daily report", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// mayReadReport allows the member's own, a read scope, or whoever may decide it.
func mayReadReport(ctx context.Context, a app.Application, tid tenancy.ID, member string) error {
	if own, ok := authn.CanonicalID(authn.ActorMembershipID(ctx)); ok && own == member {
		return nil
	}
	scope, err := reportScope(ctx, a)
	if err != nil || scope == nil || slices.Contains(scope, member) {
		return err
	}
	reached, err := reportReviewable(ctx, a, tid, []string{member})
	if err == nil && len(reached) == 0 {
		err = dailyreport.ErrNotFound
	}
	return err
}

func handleReportToday(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		member, ok := callerMember(w, r)
		if !ok {
			return
		}
		today, err := a.Queries.Reports.Today(r.Context(), query.ReportTodayQuery{TenantID: tid, Member: member})
		if err != nil {
			answerError(w, r, log, "today's report", err)
			return
		}
		out := ReportTodayDto{
			BusinessDate: today.BusinessDate.Format(time.DateOnly), ReportMode: string(today.Mode),
			DueAt: timeOrNil(today.DueAt), Counts: today.Counts, CountsUnavailable: today.CountsUnavailable,
		}
		if today.Report != nil {
			names, _, err := memberNames(r.Context(), a, tid)
			if err != nil {
				answerError(w, r, log, "today's report", err)
				return
			}
			out.Report = new(reportDto(*today.Report, names))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleCreateReport(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		member, ok := callerMember(w, r)
		var req CreateReportRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		date, err := time.Parse(time.DateOnly, req.Date)
		if err != nil {
			writeFieldError(w, "date", "invalid")
			return
		}
		id, err := a.Commands.CreateReport.Handle(r.Context(), command.CreateReportCommand{
			TenantID: tid, Member: member, Date: date, Notes: req.Notes, Plan: req.Plan,
		})
		if err != nil {
			answerError(w, r, log, "create daily report", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedReportResponse{ID: string(id)})
	})
}

func handleEditReport(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		if !ok {
			return
		}
		id, ok := reportID(w, r)
		var req EditReportRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		err := a.Commands.EditReport.Handle(r.Context(), command.EditReportCommand{TenantID: tid, ID: id, Actor: actor, Notes: req.Notes, Plan: req.Plan})
		answerReport(w, r, log, a, tid, id, "edit daily report", err)
	})
}

func handleSubmitReport(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		if !ok {
			return
		}
		id, ok := reportID(w, r)
		if !ok {
			return
		}
		err := a.Commands.SubmitReport.Handle(r.Context(), command.SubmitReportCommand{TenantID: tid, ID: id, Actor: actor})
		answerReport(w, r, log, a, tid, id, "submit daily report", err)
	})
}

// handleDecideReport runs an approval or return of another member's report.
func handleDecideReport(log *slog.Logger, a app.Application, what string,
	write func(context.Context, command.DecideReportCommand) error,
) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		if !ok {
			return
		}
		id, ok := reportID(w, r)
		var req DecisionCommentRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		d, err := a.Queries.Reports.Get(r.Context(), query.GetReportQuery{TenantID: tid, ID: id})
		if err == nil && d.Report.Member == actor {
			err = dailyreport.ErrSelfDecision
		}
		if err == nil {
			var reached []string
			if reached, err = reportReviewable(r.Context(), a, tid, []string{d.Report.Member}); err == nil && len(reached) == 0 {
				err = dailyreport.ErrNotFound
			}
		}
		if err == nil {
			err = write(r.Context(), command.DecideReportCommand{TenantID: tid, ID: id, By: actor, Comment: req.Comment})
		}
		answerReport(w, r, log, a, tid, id, what, err)
	})
}

// reportsRequest is what the report list's parser makes of a request.
type reportsRequest struct {
	query.ListReportsQuery
	names map[string]string
	kind  pagination.ValueKind
}

// reportsListRequest reads the list's query; it writes the problem itself when it refuses.
func reportsListRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID) (reportsRequest, bool) {
	q := r.URL.Query()
	dates, err := dailyReportsSpec.ParseDateRange(q, "date")
	if httpanswer.ListQueryProblem(w, err) {
		return reportsRequest{}, false
	}
	opt, err := dailyReportsSpec.ParseSortQuery(q)
	if httpanswer.ListQueryProblem(w, err) {
		return reportsRequest{}, false
	}
	cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListPeopleDailyReports, tid), opt.Sort.String(), opt.Kind)
	if httpanswer.ListQueryProblem(w, err) {
		return reportsRequest{}, false
	}
	size, ok := httpanswer.PageSize(w, q.Get("page_size"))
	if !ok {
		return reportsRequest{}, false
	}
	in := query.ListReportsQuery{TenantID: tid, State: dailyreport.State(q.Get("state")), Sort: opt.Sort.String(), Cursor: cursor, PageSize: size}
	if in.State != "" && !slices.Contains(dailyReportsSpec.URLValues["state"].Values(), string(in.State)) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "state is not a report state")
		return reportsRequest{}, false
	}
	if dates.From != nil {
		in.From = *dates.From
	}
	if dates.To != nil {
		in.To = *dates.To
	}
	member := q.Get("member")
	if member != "" {
		if member, ok = authn.CanonicalID(member); !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "member must be a UUID")
			return reportsRequest{}, false
		}
	}
	names, everyone, err := memberNames(r.Context(), a, tid)
	if err != nil {
		answerError(w, r, log, "list daily reports", err)
		return reportsRequest{}, false
	}
	box := q.Get("box")
	if box == "to_review" {
		in.State = dailyreport.Submitted
	}
	var boxOK bool
	if in.Members, boxOK = reportBox(w, r, log, a, tid, box, everyone); !boxOK {
		return reportsRequest{}, false
	}
	if member != "" {
		in.Members = only(in.Members, []string{member})
	}
	return reportsRequest{ListReportsQuery: in, names: names, kind: opt.Kind}, true
}

func handleListReports(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		in, ok := reportsListRequest(w, r, log, a, tid)
		if !ok {
			return
		}
		page, err := a.Queries.Reports.List(r.Context(), in.ListReportsQuery)
		if err != nil {
			answerError(w, r, log, "list daily reports", err)
			return
		}
		items := make([]DailyReportDto, 0, len(page.Items))
		for _, s := range page.Items {
			items = append(items, reportDto(s, in.names))
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListReportsResponse{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor})
	})
}
