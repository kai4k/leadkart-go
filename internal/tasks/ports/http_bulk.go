package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// badRequest is a 400 answer: the wire code and what to tell the caller.
type badRequest struct{ code, message string }

// bulkCommand turns the request body into the command, or the 400 that names what is malformed.
// The selection rule is the CRM bulk transfer's: exactly one of work_item_ids and
// from_assignee_membership_id.
func bulkCommand(req BulkReassignWorkItemsRequest, tid tenant.ID, actedBy string) (command.BulkReassignWorkItemsCommand, *badRequest) {
	to, ok := authn.CanonicalID(req.ToAssigneeMembershipID)
	if !ok {
		return command.BulkReassignWorkItemsCommand{}, &badRequest{errCodeInvalidMembershipID, "to_assignee_membership_id must be a UUID"}
	}
	cmd := command.BulkReassignWorkItemsCommand{TenantID: tid, ToAssignee: to, ActedBy: actedBy, Reason: strings.TrimSpace(req.Reason)}
	for _, raw := range req.WorkItemIDs {
		id, ok := authn.CanonicalID(raw)
		if !ok {
			return command.BulkReassignWorkItemsCommand{}, &badRequest{errCodeInvalidWorkItemID, "work_item_ids must be UUIDs"}
		}
		cmd.WorkItemIDs = append(cmd.WorkItemIDs, workitem.ID(id))
	}
	if len(cmd.WorkItemIDs) > bulktransfer.Max {
		return command.BulkReassignWorkItemsCommand{}, &badRequest{errCodeTooManyWorkItems, "at most 500 work_item_ids per call"}
	}
	if req.FromAssigneeMembershipID != "" {
		from, ok := authn.CanonicalID(req.FromAssigneeMembershipID)
		if !ok {
			return command.BulkReassignWorkItemsCommand{}, &badRequest{errCodeInvalidMembershipID, "from_assignee_membership_id must be a UUID"}
		}
		cmd.FromAssignee = from
	}
	if bulktransfer.CheckSelection(len(cmd.WorkItemIDs), cmd.FromAssignee) != nil {
		return command.BulkReassignWorkItemsCommand{}, &badRequest{errCodeInvalidSelection, "name either work_item_ids or from_assignee_membership_id, not both"}
	}
	return cmd, nil
}

// handleBulkReassignWorkItems is POST /api/v1/tasks/work-items/bulk-reassign (ADR 0076 L6): move a
// list of tasks, or every open task a member holds, to one active member. It answers its own
// envelope (ADR 0074 section 4), not a work item. Order of answers (W2): 400 malformed, 403 a
// source member outside the caller's scope, 422 reason and target, then the per-task result.
func handleBulkReassignWorkItems(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req BulkReassignWorkItemsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		cmd, bad := bulkCommand(req, tenant.ID(effTenant), c.MembershipID)
		if bad != nil {
			writeError(w, http.StatusBadRequest, bad.code, bad.message)
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		if cmd.FromAssignee != "" && !scope.Allows(cmd.FromAssignee) {
			writeError(w, http.StatusForbidden, errCodeForbidden, "from_assignee_membership_id is outside your scope")
			return
		}
		if cmd.Reason == "" {
			writeError(w, http.StatusUnprocessableEntity, errCodeReasonRequired, "reason is required for a bulk transfer")
			return
		}
		cmd.OnlyVisibleTo = visibilityOf(scope, c.MembershipID)
		cmd.AnyActiveMember = scope.Unrestricted()

		out, err := a.Commands.BulkReassign.Handle(r.Context(), cmd)
		switch {
		// ADR 0076 W5: unknown, inactive and outside-the-scope targets are one answer
		case errors.Is(err, command.ErrForbiddenReassign), errors.Is(err, command.ErrInvalidAssignee):
			writeError(w, http.StatusUnprocessableEntity, errCodeAssigneeNotEligible, "the new assignee must be an active member inside your scope")
			return
		case errors.Is(err, bulktransfer.ErrSelection):
			writeError(w, http.StatusBadRequest, errCodeInvalidSelection, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "tasks: bulk reassign work items", "err", err)
			writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		resp := BulkReassignWorkItemsResponse{BatchID: out.BatchID, Moved: out.Moved, Skipped: make([]BulkReassignSkipped, 0, len(out.Skipped)), Remaining: out.Remaining}
		for _, s := range out.Skipped {
			resp.Skipped = append(resp.Skipped, BulkReassignSkipped{WorkItemID: s.WorkItemID.String(), Code: s.Code})
		}
		writeJSON(w, http.StatusOK, resp)
	})
}

// handleHandoverSummary is GET /api/v1/tasks/work-items/handover-summary?assignee={memberId}: the
// open tasks one member holds, by state, so a manager sees what a leaver leaves behind. A member
// outside the caller's scope is 403, the same answer the CRM summary gives.
func handleHandoverSummary(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		member, ok := authn.CanonicalID(r.URL.Query().Get("assignee"))
		if !ok {
			writeError(w, http.StatusBadRequest, errCodeInvalidMembershipID, "assignee must be a UUID")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		if !scope.Allows(member) {
			writeError(w, http.StatusForbidden, errCodeForbidden, "assignee is outside your scope")
			return
		}
		v, err := a.Queries.HandoverSummary.Handle(r.Context(), query.HandoverSummaryQuery{TenantID: tenant.ID(effTenant), Member: member})
		if err != nil {
			log.ErrorContext(r.Context(), "tasks: handover summary", "err", err)
			writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		writeJSON(w, http.StatusOK, HandoverSummaryResponse{
			AssigneeMembershipID: member,
			Open:                 v.Pending + v.InProgress + v.Overdue,
			OpenByState:          map[string]int{"pending": v.Pending, "in_progress": v.InProgress, "overdue": v.Overdue},
		})
	})
}
