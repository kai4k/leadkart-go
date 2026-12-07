package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/bulktransfer"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// bulkCommand turns the request body into the command, or the 400 that names what is malformed.
// The shape rules (target, ids, source member, exactly-one-of selection) are the shared
// bulktransfer parse; the stages are CRM's own.
func bulkCommand(req BulkAssignLeadsRequest, tid tenant.ID, actedBy string) (command.BulkAssignLeadsCommand, bulktransfer.Request, *bulktransfer.Problem) {
	parsed, bad := bulktransfer.Parse(
		bulktransfer.Request{To: req.ToAssigneeMembershipID, Reason: req.Reason, IDs: req.LeadIDs, From: req.FromAssigneeMembershipID, Batch: req.FromBatchID},
		authn.CanonicalID, bulktransfer.Codes{InvalidID: errCodeInvalidLeadID, TooMany: errCodeTooManyLeads})
	if bad != nil {
		return command.BulkAssignLeadsCommand{}, bulktransfer.Request{}, bad
	}
	cmd := command.BulkAssignLeadsCommand{TenantID: tid, ToAssignee: parsed.To, ActedBy: actedBy, Reason: parsed.Reason, FromAssignee: parsed.From, FromBatch: parsed.Batch}
	for _, id := range parsed.IDs {
		cmd.LeadIDs = append(cmd.LeadIDs, crmlead.ID(id))
	}
	for _, raw := range req.Stages {
		st, err := crmlead.ParseStage(raw)
		if err != nil {
			return command.BulkAssignLeadsCommand{}, bulktransfer.Request{}, &bulktransfer.Problem{Status: http.StatusBadRequest, Code: errCodeInvalidStage, Message: err.Error()}
		}
		cmd.Stages = append(cmd.Stages, st)
	}
	return cmd, parsed, nil
}

// handleHandoverSummary is GET /api/v1/crm/leads/handover-summary?assignee={memberId}: what one
// member holds (leads by stage, pending reminders), so a manager sees what a leaver leaves behind.
// A member outside the caller's scope is 403, the same answer the lead list gives for ?assignee=.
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
		ls, err := resolveScope(r.Context(), a)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: lead scope unresolved", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		if !ls.Allows(member) {
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeForbidden, "assignee is outside your scope")
			return
		}
		h, err := a.Holdings.HoldingsOf(r.Context(), tenant.ID(effTenant), member)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: handover summary", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, HandoverSummaryResponse{AssigneeMembershipID: member, LeadsByStage: h.LeadsByStage, PendingReminders: h.PendingReminders})
	})
}

// handleBulkAssignLeads is POST /api/v1/crm/leads/bulk-assign (ADR 0076 L6): transfer a list of
// leads, or everything a member holds, to one member, in every stage. It answers its own envelope
// (ADR 0074 section 4), not a lead. Order of answers (W2): 400 malformed, 403 a source member
// outside the caller's scope, 422 reason and target, then the per-lead result.
func handleBulkAssignLeads(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req BulkAssignLeadsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		cmd, parsed, bad := bulkCommand(req, tid, c.MembershipID)
		if bad != nil {
			httpanswer.WriteProblem(w, bad.Status, bad.Code, bad.Message)
			return
		}
		ls, err := resolveScope(r.Context(), a)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: lead scope unresolved", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		if cmd.FromAssignee != "" && !ls.Allows(cmd.FromAssignee) {
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeForbidden, "from_assignee_membership_id is outside your scope")
			return
		}
		if bad := parsed.Validate(); bad != nil {
			httpanswer.WriteProblem(w, bad.Status, bad.Code, bad.Message)
			return
		}
		cmd.OnlyAssignedTo, cmd.Scope = scopeAssignees(ls), ls

		out, err := a.Commands.BulkAssignLeads.Handle(r.Context(), cmd)
		switch {
		case errors.Is(err, command.ErrAssigneeNotEligible):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeAssigneeNotEligible, "the new assignee must be a current member (not one who has left) inside your scope")
			return
		case errors.Is(err, command.ErrBulkSelection):
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidSelection, err.Error())
			return
		case errors.Is(err, textlimit.ErrInvalid):
			writeTooLong(w, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "crm: bulk assign leads", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		resp := BulkAssignLeadsResponse{BatchID: out.BatchID, Assigned: out.Assigned, Skipped: make([]BulkAssignSkipped, 0, len(out.Skipped)), Remaining: out.Remaining}
		for _, s := range out.Skipped {
			resp.Skipped = append(resp.Skipped, BulkAssignSkipped{LeadID: s.ID.String(), Code: s.Code})
		}
		httpanswer.WriteJSON(w, http.StatusOK, resp)
	})
}
