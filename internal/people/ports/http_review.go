package ports

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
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
	"github.com/leadkart/leadkart-go/internal/people/domain/perfreview"
)

func addReviewRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	p := permission.IdentityPermissions.People
	// Acknowledging is the member's own side and needs no review permission.
	own := authn.RequireAnyPermission(verifier, stampValidator,
		p.Attendance.Record, p.Reports.Submit, p.Reviews.ReadTeam, p.Reviews.ReadAll, p.Reviews.Write)
	// Own reviews and month summary need no permission; the handlers narrow everyone else's by scope.
	// Outside an operator scope: an ungated read may not honour X-Tenant-Id.
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)
	team := authn.RequireAnyPermission(verifier, stampValidator, p.Reviews.ReadTeam, p.Reviews.ReadAll)
	write := authn.RequirePermission(verifier, stampValidator, p.Reviews.Write)
	mux.Handle("GET /api/v1/people/reviews", authn.RejectTenantScope(signedIn(handleListReviews(log, a))))
	mux.Handle("GET /api/v1/people/reviews/board", team(handleReviewBoard(log, a)))
	mux.Handle("GET /api/v1/people/reviews/{reviewId}", authn.RejectTenantScope(signedIn(handleGetReview(log, a))))
	mux.Handle("GET /api/v1/people/month-summary", authn.RejectTenantScope(signedIn(handleMonthSummary(log, a))))
	mux.Handle("POST /api/v1/people/reviews", write(handleCreateReview(log, a)))
	mux.Handle("PATCH /api/v1/people/reviews/{reviewId}", write(handleEditReview(log, a)))
	mux.Handle("POST /api/v1/people/reviews/{reviewId}/share", write(handleShareReview(log, a)))
	mux.Handle("POST /api/v1/people/reviews/{reviewId}/acknowledge", own(handleAcknowledgeReview(log, a)))

	att := authn.RequireAnyPermission(verifier, stampValidator, p.Attendance.ReadTeam, p.Attendance.ReadAll)
	mux.Handle("GET /api/v1/people/team-today", att(handleTeamToday(log, a)))
}

var errReviewMemberNotFound = errors.New("review: member not found")

func answerReviewError(w http.ResponseWriter, err error) bool {
	var field perfreview.FieldError
	switch {
	case errors.As(err, &field):
		writeFieldError(w, field.Field, "invalid")
	case errors.Is(err, perfreview.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeReviewNotFound, "review not found")
	case errors.Is(err, errReviewMemberNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeReviewMemberNotFound, "member not found")
	case errors.Is(err, perfreview.ErrExists):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeReviewExists, "this month already has a review")
	case errors.Is(err, perfreview.ErrAcknowledged):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeReviewAcknowledged, "an acknowledged review cannot be changed")
	case errors.Is(err, perfreview.ErrPeriodInFuture):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodePeriodInFuture, "a month that has not started cannot be reviewed")
	case errors.Is(err, perfreview.ErrNotReviewer):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeNotReviewer, "only its reviewer changes a review")
	case errors.Is(err, perfreview.ErrSelfDecision):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeSelfDecision, "nobody writes their own review")
	default:
		return false
	}
	return true
}

func reviewScope(ctx context.Context, a app.Application) ([]string, error) {
	p := permission.IdentityPermissions.People.Reviews
	return scoped(ctx, a, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
}

// mayWriteReview refuses the caller's own month and anyone out of the writer's reach.
func mayWriteReview(ctx context.Context, a app.Application, tid tenancy.ID, actor, member string, notFound error) error {
	if member == actor {
		return perfreview.ErrSelfDecision
	}
	p := permission.IdentityPermissions.People.Reviews
	reached, err := coveredBy(ctx, a, tid, []string{member}, authn.ReachPerms{Company: p.ReadAll, Team: p.Write})
	if err == nil && len(reached) == 0 {
		err = notFound
	}
	return err
}

func reviewID(w http.ResponseWriter, r *http.Request) (perfreview.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("reviewId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidID, "reviewId path parameter must be a UUID")
	}
	return perfreview.ID(id), ok
}

func reviewDto(s perfreview.Snapshot, names map[string]string, viewer string) ReviewDto {
	out := ReviewDto{
		ID: string(s.ID), MembershipID: s.Member, MemberName: names[s.Member], Month: s.PeriodMonth.Format(monthLayout),
		ReviewerMembershipID: s.Reviewer, ReviewerName: names[s.Reviewer], Rating: s.Content.Rating,
		Strengths: s.Content.Strengths, Improvements: s.Content.Improvements, Goals: s.Content.Goals,
		ManagerNote: s.Content.ManagerNote, State: string(s.State), SharedAt: timeOrNil(s.SharedAt),
		AmendedAt: timeOrNil(s.AmendedAt), AcknowledgedAt: timeOrNil(s.AcknowledgedAt),
		AcknowledgementComment: s.AckComment, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}
	if s.Member == viewer {
		out.ManagerNote = ""
	}
	return out
}

// loadReview reads a review the caller may see: their own once shared, or one in their read scope.
func loadReview(ctx context.Context, a app.Application, tid tenancy.ID, id perfreview.ID) (perfreview.Snapshot, error) {
	s, err := a.Queries.Reviews.Get(ctx, query.GetReviewQuery{TenantID: tid, ID: id})
	if err != nil {
		return s, err
	}
	viewer, ok := authn.CanonicalID(authn.ActorMembershipID(ctx))
	if s.HiddenFrom(viewer) {
		return s, perfreview.ErrNotFound
	}
	if ok && viewer == s.Member {
		return s, nil
	}
	scope, err := reviewScope(ctx, a)
	if err == nil && scope != nil && !slices.Contains(scope, s.Member) {
		err = perfreview.ErrNotFound
	}
	return s, err
}

func readReview(ctx context.Context, a app.Application, tid tenancy.ID, s perfreview.Snapshot) (ReviewDto, error) {
	names, _, err := memberNames(ctx, a, tid)
	if err != nil {
		return ReviewDto{}, err
	}
	viewer, _ := authn.CanonicalID(authn.ActorMembershipID(ctx))
	return reviewDto(s, names, viewer), nil
}

func answerReview(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenancy.ID, id perfreview.ID, what string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[ReviewDto]{
		Log: log, What: "read review after write", Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { answerError(w, r, log, what, err) },
		Read: func(ctx context.Context) (ReviewDto, error) {
			s, err := a.Queries.Reviews.Get(ctx, query.GetReviewQuery{TenantID: tid, ID: id})
			if err != nil {
				return ReviewDto{}, err
			}
			return readReview(ctx, a, tid, s)
		},
		WriteJSON: httpanswer.WriteJSON,
	})
}

func handleGetReview(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		id, ok := reviewID(w, r)
		if !ok {
			return
		}
		s, err := loadReview(r.Context(), a, tid, id)
		var dto ReviewDto
		if err == nil {
			dto, err = readReview(r.Context(), a, tid, s)
		}
		if err != nil {
			answerError(w, r, log, "get review", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

func content(c ReviewContentRequest) perfreview.Content {
	return perfreview.Content{Rating: c.Rating, Strengths: c.Strengths, Improvements: c.Improvements, Goals: c.Goals, ManagerNote: c.ManagerNote}
}

func handleCreateReview(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		var req CreateReviewRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		member, ok := authn.CanonicalID(req.Member)
		if !ok {
			writeFieldError(w, "member", "invalid")
			return
		}
		month, err := time.Parse(monthLayout, req.Month)
		if err != nil {
			writeFieldError(w, "month", "invalid")
			return
		}
		var id perfreview.ID
		if err = mayWriteReview(r.Context(), a, tid, actor, member, errReviewMemberNotFound); err == nil {
			id, err = a.Commands.CreateReview.Handle(r.Context(), command.CreateReviewCommand{
				TenantID: tid, Member: member, Reviewer: actor, Month: month, Content: content(req.ReviewContentRequest),
			})
		}
		if err != nil {
			answerError(w, r, log, "create review", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreatedReviewResponse{ID: string(id)})
	})
}

// writableReview loads a review and checks the caller may write it.
func writableReview(ctx context.Context, a app.Application, tid tenancy.ID, actor string, id perfreview.ID) error {
	s, err := a.Queries.Reviews.Get(ctx, query.GetReviewQuery{TenantID: tid, ID: id})
	if err != nil {
		return err
	}
	if s.Member == actor && s.State == perfreview.Draft {
		return perfreview.ErrNotFound
	}
	return mayWriteReview(ctx, a, tid, actor, s.Member, perfreview.ErrNotFound)
}

func handleEditReview(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		if !ok {
			return
		}
		id, ok := reviewID(w, r)
		var req ReviewContentRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		err := writableReview(r.Context(), a, tid, actor, id)
		if err == nil {
			err = a.Commands.EditReview.Handle(r.Context(), command.EditReviewCommand{TenantID: tid, ID: id, Actor: actor, Content: content(req)})
		}
		answerReview(w, r, log, a, tid, id, "edit review", err)
	})
}

func handleShareReview(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		if !ok {
			return
		}
		id, ok := reviewID(w, r)
		if !ok {
			return
		}
		err := writableReview(r.Context(), a, tid, actor, id)
		if err == nil {
			err = a.Commands.ShareReview.Handle(r.Context(), command.ShareReviewCommand{TenantID: tid, ID: id, Actor: actor})
		}
		answerReview(w, r, log, a, tid, id, "share review", err)
	})
}

func handleAcknowledgeReview(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		actor, ok := callerMember(w, r)
		if !ok {
			return
		}
		id, ok := reviewID(w, r)
		var req DecisionCommentRequest
		if !ok || !decodeStrict(w, r, &req) {
			return
		}
		s, err := a.Queries.Reviews.Get(r.Context(), query.GetReviewQuery{TenantID: tid, ID: id})
		if err == nil && (s.Member != actor || s.State == perfreview.Draft) {
			err = perfreview.ErrNotFound
		}
		if err == nil {
			err = a.Commands.AcknowledgeReview.Handle(r.Context(), command.AcknowledgeReviewCommand{TenantID: tid, ID: id, By: actor, Comment: req.Comment})
		}
		answerReview(w, r, log, a, tid, id, "acknowledge review", err)
	})
}

// queryMonth reads ?month=YYYY-MM; empty answers the zero month.
func queryMonth(w http.ResponseWriter, raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, true
	}
	month, err := time.Parse(monthLayout, raw)
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "month must be YYYY-MM")
	}
	return month, err == nil
}

func handleListReviews(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		opt, err := reviewsSpec.ParseSortQuery(q)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListPeopleReviews, tid), opt.Sort.String(), opt.Kind)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		month, ok := queryMonth(w, q.Get("month"))
		if !ok {
			return
		}
		in := query.ListReviewsQuery{TenantID: tid, State: perfreview.State(q.Get("state")), Month: month, Cursor: cursor, PageSize: size}
		if in.State != "" && !slices.Contains(reviewsSpec.URLValues["state"].Values(), string(in.State)) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "state is not a review state")
			return
		}
		names, everyone, err := memberNames(r.Context(), a, tid)
		if err != nil {
			answerError(w, r, log, "list reviews", err)
			return
		}
		viewer, _ := authn.CanonicalID(authn.ActorMembershipID(r.Context()))
		in.Viewer = viewer
		switch q.Get("box") {
		case "", "mine":
			own, ok := callerMember(w, r)
			if !ok {
				return
			}
			in.Members = []string{own}
		case "team":
			in.Members, err = reviewScope(r.Context(), a)
			if err != nil {
				answerError(w, r, log, "list reviews", err)
				return
			}
			if in.Members == nil {
				in.Members = everyone
			}
			// The caller's own draft must never show here.
			in.Members = slices.DeleteFunc(slices.Clone(in.Members), func(m string) bool { return m == viewer })
		default:
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "box must be mine or team")
			return
		}
		if member := q.Get("member"); member != "" {
			if member, ok = authn.CanonicalID(member); !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "member must be a UUID")
				return
			}
			in.Members = only(in.Members, []string{member})
		}
		page, err := a.Queries.Reviews.List(r.Context(), in)
		if err != nil {
			answerError(w, r, log, "list reviews", err)
			return
		}
		items := make([]ReviewDto, 0, len(page.Items))
		for _, s := range page.Items {
			items = append(items, reviewDto(s, names, viewer))
		}
		httpanswer.WriteJSON(w, http.StatusOK, ListReviewsResponse{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor})
	})
}

func handleReviewBoard(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		sort, search, ok := sortQuery(w, q, tid, reviewBoardSpec)
		if !ok {
			return
		}
		month, ok := queryMonth(w, q.Get("month"))
		if !ok {
			return
		}
		if month.IsZero() {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "month is required")
			return
		}
		state := q.Get("state")
		if state != "" && !slices.Contains(reviewBoardSpec.URLValues["state"].Values(), state) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "state is not a review state")
			return
		}
		members, err := reviewScope(r.Context(), a)
		if err != nil {
			answerError(w, r, log, "review board", err)
			return
		}
		self, _ := authn.CanonicalID(authn.ActorMembershipID(r.Context()))
		page, err := a.Queries.Reviews.Board(r.Context(), query.ReviewBoardQuery{
			TenantID: tid, Month: month, Members: members, Self: self, State: state,
			Department: q.Get("department"), Search: search, Sort: sort,
		})
		if err != nil {
			answerError(w, r, log, "review board", err)
			return
		}
		out := ReviewBoardResponse{Month: month.Format(monthLayout), Items: make([]ReviewBoardRowDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, row := range page.Items {
			dto := ReviewBoardRowDto{Member: memberDto(row.Member), State: row.State()}
			// another's draft still counts as started, but says nothing more
			if row.Review != nil && !row.Review.HiddenFrom(self) {
				dto.ReviewID, dto.Rating = string(row.Review.ID), row.Review.Content.Rating
			}
			out.Items = append(out.Items, dto)
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleMonthSummary(log *slog.Logger, a app.Application) http.Handler {
	return handle(func(w http.ResponseWriter, r *http.Request, tid tenancy.ID) {
		q := r.URL.Query()
		self, _ := authn.CanonicalID(authn.ActorMembershipID(r.Context()))
		member := strings.TrimSpace(q.Get("member"))
		if member == "" {
			member = self
		}
		member, ok := authn.CanonicalID(member)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "member must be a UUID")
			return
		}
		month, ok := queryMonth(w, q.Get("month"))
		if !ok {
			return
		}
		if month.IsZero() {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidQuery, "month is required")
			return
		}
		if member != self {
			scope, err := reviewScope(r.Context(), a)
			if err == nil && scope != nil && !slices.Contains(scope, member) {
				err = errReviewMemberNotFound
			}
			var names map[string]string
			if err == nil {
				names, _, err = memberNames(r.Context(), a, tid)
			}
			if err == nil {
				if _, known := names[member]; !known {
					err = errReviewMemberNotFound
				}
			}
			if err != nil {
				answerError(w, r, log, "month summary", err)
				return
			}
		}
		s, err := a.Queries.Reviews.Month(r.Context(), query.MonthSummaryQuery{TenantID: tid, Member: member, Month: month})
		if err != nil {
			answerError(w, r, log, "month summary", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, ReviewMonthSummaryDto{
			Month: month.Format(monthLayout), Attendance: totalsDto(s.Attendance), Reports: ReportTallyDto(s.Reports),
			Counts: s.Counts, CountsUnavailable: s.CountsUnavailable,
		})
	})
}
