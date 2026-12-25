package ports

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// workItemCall is the tenant, task and caller of one /work-items/{workItemId} request.
type workItemCall struct {
	tid    tenancy.ID
	id     workitem.ID
	member string
}

func parseWorkItemCall(w http.ResponseWriter, r *http.Request) (workItemCall, bool) {
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	c, claimed := authn.ClaimsFromContext(r.Context())
	if !ok || !claimed {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return workItemCall{}, false
	}
	id, ok := parseWorkItemID(w, r)
	if !ok {
		return workItemCall{}, false
	}
	return workItemCall{tid: tenancy.ID(effTenant), id: id, member: c.MembershipID}, true
}

// decodeOptional reads a body that may be absent.
func decodeOptional[T any](w http.ResponseWriter, r *http.Request, into *T) bool { // arch-test:bare-any-generic — any request struct.
	if err := json.NewDecoder(r.Body).Decode(into); err != nil && !errors.Is(err, io.EOF) {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
		return false
	}
	return true
}

func handleSubmitWorkItem(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call, ok := parseWorkItemCall(w, r)
		if !ok {
			return
		}
		var req SubmitWorkItemRequest
		if !decodeOptional(w, r, &req) {
			return
		}
		vis, ok := visibilityOr500(w, r, log, a, call.member)
		if !ok {
			return
		}
		err := a.Commands.SubmitWorkItem.Handle(r.Context(), command.SubmitWorkItemCommand{
			TenantID: call.tid, WorkItemID: call.id, ActorID: call.member, Note: req.Note, OnlyVisibleTo: vis,
		})
		writeWorkItemResult(w, log, r, a, call.tid, call.id, "submit work item", err)
	})
}

type reviewDecider interface {
	Handle(ctx context.Context, cmd command.ReviewDecisionCommand) error
}

// handleReviewDecision serves approve and return. The route asks only for read, since any member may
// be named reviewer; the command decides who may.
func handleReviewDecision(log *slog.Logger, a app.Application, op string, decider reviewDecider) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call, ok := parseWorkItemCall(w, r)
		if !ok {
			return
		}
		var req ReviewDecisionRequest
		if !decodeOptional(w, r, &req) {
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		cmd := command.ReviewDecisionCommand{
			TenantID: call.tid, WorkItemID: call.id, ActorID: call.member, Comment: req.Comment,
			OnlyVisibleTo: visibilityOf(scope, call.member),
		}
		if authn.Satisfies(r.Context(), permission.IdentityPermissions.Tasks.WorkItems.Reassign) {
			cmd.MayDecideFor = scope.Allows
		}
		writeWorkItemResult(w, log, r, a, call.tid, call.id, op, decider.Handle(r.Context(), cmd))
	})
}

func handleGetWorkItemReviews(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call, ok := parseWorkItemCall(w, r)
		if !ok {
			return
		}
		// the scope check of the single read comes first
		_, err := readWorkItemDto(r.Context(), a, call.tid, call.id)
		var reviews []query.ReviewView
		if err == nil {
			reviews, err = a.Queries.ListReviews.Handle(r.Context(), query.ListReviewsQuery{TenantID: call.tid, WorkItemID: call.id})
		}
		switch {
		case errors.Is(err, query.ErrWorkItemNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeWorkItemNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "tasks: list reviews", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListWorkItemReviewsResponse{Items: make([]WorkItemReviewDto, 0, len(reviews))}
		for _, v := range reviews {
			out.Items = append(out.Items, WorkItemReviewDto{
				Decision: v.Decision, ByMembershipID: v.ActorID, Comment: v.Comment, At: v.At,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// reviewErrorCode names a review or reminder refusal; ok false means err is something else.
func reviewErrorCode(err error) (status int, code string, ok bool) {
	for _, m := range []struct {
		err    error
		status int
		code   string
	}{
		{workitem.ErrReviewRequired, http.StatusConflict, errCodeReviewRequired},
		{workitem.ErrReviewNotRequired, http.StatusConflict, errCodeReviewNotRequired},
		{workitem.ErrNotInReview, http.StatusConflict, errCodeNotInReview},
		{workitem.ErrNotAssignee, http.StatusForbidden, errCodeNotAssignee},
		{workitem.ErrNotReviewer, http.StatusForbidden, errCodeNotReviewer},
		{workitem.ErrSelfDecision, http.StatusForbidden, errCodeSelfDecision},
		{workitem.ErrReviewerRequired, http.StatusUnprocessableEntity, errCodeReviewerRequired},
		{workitem.ErrInvalidRemind, http.StatusUnprocessableEntity, errCodeInvalidRemindBefore},
		{workitem.ErrRemindNotAllowed, http.StatusUnprocessableEntity, errCodeRemindNotAllowed},
	} {
		if errors.Is(err, m.err) {
			return m.status, m.code, true
		}
	}
	return 0, "", false
}
