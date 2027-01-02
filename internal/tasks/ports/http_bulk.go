package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// bulkCommand turns the request body into the command, or the 400 that names what is malformed:
// the shared bulktransfer parse, the same one the CRM bulk assignment uses.
func bulkCommand(req BulkReassignWorkItemsRequest, tid tenancy.ID, actedBy string) (command.BulkReassignWorkItemsCommand, bulktransfer.Request, *bulktransfer.Problem) {
	parsed, bad := bulktransfer.Parse(
		bulktransfer.Request{To: req.ToAssigneeMembershipID, Reason: req.Reason, IDs: req.WorkItemIDs, From: req.FromAssigneeMembershipID},
		authn.CanonicalID, bulktransfer.Codes{InvalidID: errCodeInvalidWorkItemID, TooMany: errCodeTooManyWorkItems})
	if bad != nil {
		return command.BulkReassignWorkItemsCommand{}, bulktransfer.Request{}, bad
	}
	cmd := command.BulkReassignWorkItemsCommand{TenantID: tid, ToAssignee: parsed.To, ActedBy: actedBy, Reason: parsed.Reason, FromAssignee: parsed.From}
	for _, id := range parsed.IDs {
		cmd.WorkItemIDs = append(cmd.WorkItemIDs, workitem.ID(id))
	}
	return cmd, parsed, nil
}

// handleBulkReassignWorkItems is POST /api/v1/tasks/work-items/bulk-reassign (ADR 0076 L6): move a
// list of tasks, or every open task a member holds, to one active member. It answers its own
// envelope (ADR 0074 section 4), not a work item. Order of answers (W2): 400 malformed, 403 a
// source member outside the caller's scope, 422 reason and target, then the per-task result.
func handleBulkReassignWorkItems(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req BulkReassignWorkItemsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		cmd, parsed, bad := bulkCommand(req, tenancy.ID(effTenant), c.MembershipID)
		if bad != nil {
			httpanswer.WriteProblem(w, bad.Status, bad.Code, bad.Message)
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		if cmd.FromAssignee != "" && !scope.Allows(cmd.FromAssignee) {
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeForbidden, "from_assignee_membership_id is outside your scope")
			return
		}
		if bad := parsed.Validate(); bad != nil {
			httpanswer.WriteProblem(w, bad.Status, bad.Code, bad.Message)
			return
		}
		cmd.OnlyVisibleTo = visibilityOf(scope, c.MembershipID)
		targets, ok := targetsOr500(w, r, log, a)
		if !ok {
			return
		}
		cmd.MayAssignTo = targets.MayAssignTo

		out, err := a.Commands.BulkReassign.Handle(r.Context(), cmd)
		switch {
		// ADR 0076 W5: unknown, left and outside-the-scope targets are one answer
		case errors.Is(err, command.ErrForbiddenReassign), errors.Is(err, command.ErrInvalidAssignee):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAssigneeNotEligible, "the new assignee must be a current member (not one who has left) inside your scope")
			return
		case errors.Is(err, bulktransfer.ErrSelection):
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidSelection, err.Error())
			return
		case errors.Is(err, textlimit.ErrInvalid):
			writeTooLong(w, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "tasks: bulk reassign work items", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		resp := BulkReassignWorkItemsResponse{BatchID: out.BatchID, Assigned: out.Assigned, Skipped: make([]BulkReassignSkipped, 0, len(out.Skipped)), Remaining: out.Remaining}
		for _, s := range out.Skipped {
			resp.Skipped = append(resp.Skipped, BulkReassignSkipped{WorkItemID: s.ID.String(), Code: s.Code})
		}
		httpanswer.WriteJSON(w, http.StatusOK, resp)
	})
}

// handleListWorkItemAssignments is GET /api/v1/tasks/work-items/{workItemId}/assignments (ADR 0076
// A1/A2): the task's reassignment history, newest first, every row naming who moved it from whom to
// whom, when, why and in which bulk batch; members who have left stay on the rows. It follows the
// task's scope: a task the caller cannot see is 404, exactly like the detail.
func handleListWorkItemAssignments(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenancy.ID(effTenant)
		id, ok := parseWorkItemID(w, r)
		if !ok {
			return
		}
		params := r.URL.Query()
		cursor, err := pagination.Decode(params.Get("cursor"), pagination.BindTenant(pagination.ListTasksAssignments, tid))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, err.Error())
			return
		}
		pageSize, ok := httpanswer.PageSize(w, params.Get("page_size"))
		if !ok {
			return
		}
		// the task's scope decides: one the caller cannot see is 404, before anything is read
		if _, err := readWorkItemDto(r.Context(), a, tid, id); err != nil {
			if errors.Is(err, query.ErrWorkItemNotFound) {
				httpanswer.WriteProblem(w, http.StatusNotFound, errCodeWorkItemNotFound, "")
			} else {
				log.ErrorContext(r.Context(), "tasks: work item scope check", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			}
			return
		}
		page, err := a.Queries.ListAssignments.Handle(r.Context(), query.ListAssignmentsQuery{TenantID: tid, WorkItemID: id, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			log.ErrorContext(r.Context(), "tasks: list work item assignments", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListWorkItemAssignmentsResponse{Items: make([]WorkItemAssignmentDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, WorkItemAssignmentDto{
				ID: v.ID, WorkItemID: v.WorkItemID, PreviousAssignee: v.PreviousAssignee, Assignee: v.Assignee,
				AssignedBy: v.AssignedBy, BySupport: v.BySupport, Reason: v.Reason, BatchID: v.BatchID, AssignedAt: v.AssignedAt,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// handleHandoverSummary is GET /api/v1/tasks/work-items/handover-summary?assignee={memberId}: the
// open tasks one member holds, by state, so a manager sees what a leaver leaves behind. A member
// outside the caller's scope is 403, the same answer the CRM summary gives.
func handleHandoverSummary(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		member, ok := authn.CanonicalID(r.URL.Query().Get("assignee"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMembershipID, "assignee must be a UUID")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		if !scope.Allows(member) {
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeForbidden, "assignee is outside your scope")
			return
		}
		v, err := a.Queries.HandoverSummary.Handle(r.Context(), query.HandoverSummaryQuery{TenantID: tenancy.ID(effTenant), Member: member})
		if err != nil {
			log.ErrorContext(r.Context(), "tasks: handover summary", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, HandoverSummaryResponse{
			AssigneeMembershipID: member,
			Open:                 v.Pending + v.InProgress + v.Overdue,
			OpenByState:          map[string]int{"pending": v.Pending, "in_progress": v.InProgress, "overdue": v.Overdue},
		})
	})
}
