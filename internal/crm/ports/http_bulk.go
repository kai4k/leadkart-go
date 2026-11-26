package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// badRequest is a 400 answer: the wire code and what to tell the caller.
type badRequest struct{ code, message string }

// bulkCommand turns the request body into the command, or the 400 that names what is malformed.
// The selection rule: exactly one of lead_ids and from_assignee_membership_id.
func bulkCommand(req BulkAssignLeadsRequest, tid tenant.ID, actedBy string) (command.BulkAssignLeadsCommand, *badRequest) {
	to, ok := authn.CanonicalID(req.ToAssigneeMembershipID)
	if !ok {
		return command.BulkAssignLeadsCommand{}, &badRequest{errCodeInvalidMembershipID, "to_assignee_membership_id must be a UUID"}
	}
	cmd := command.BulkAssignLeadsCommand{TenantID: tid, ToAssignee: to, ActedBy: actedBy, Reason: strings.TrimSpace(req.Reason)}
	for _, raw := range req.LeadIDs {
		id, ok := authn.CanonicalID(raw)
		if !ok {
			return command.BulkAssignLeadsCommand{}, &badRequest{errCodeInvalidLeadID, "lead_ids must be UUIDs"}
		}
		cmd.LeadIDs = append(cmd.LeadIDs, crmlead.ID(id))
	}
	if len(cmd.LeadIDs) > command.MaxBulkLeads {
		return command.BulkAssignLeadsCommand{}, &badRequest{errCodeTooManyLeads, "at most 500 lead_ids per call"}
	}
	if req.FromAssigneeMembershipID != "" {
		from, ok := authn.CanonicalID(req.FromAssigneeMembershipID)
		if !ok {
			return command.BulkAssignLeadsCommand{}, &badRequest{errCodeInvalidMembershipID, "from_assignee_membership_id must be a UUID"}
		}
		cmd.FromAssignee = from
	}
	if (len(cmd.LeadIDs) == 0) == (cmd.FromAssignee == "") {
		return command.BulkAssignLeadsCommand{}, &badRequest{errCodeInvalidSelection, "name either lead_ids or from_assignee_membership_id, not both"}
	}
	for _, raw := range req.Stages {
		st, err := crmlead.ParseStage(raw)
		if err != nil {
			return command.BulkAssignLeadsCommand{}, &badRequest{errCodeInvalidStage, err.Error()}
		}
		cmd.Stages = append(cmd.Stages, st)
	}
	return cmd, nil
}

// handleHandoverSummary is GET /api/v1/crm/leads/handover-summary?assignee={memberId}: what one
// member holds (leads by stage, pending reminders), so a manager sees what a leaver leaves behind.
// A member outside the caller's scope is 403, the same answer the lead list gives for ?assignee=.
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
		ls, err := resolveScope(r.Context(), a)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: lead scope unresolved", "err", err)
			writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		if !ls.Allows(member) {
			writeError(w, http.StatusForbidden, errCodeForbidden, "assignee is outside your scope")
			return
		}
		h, err := a.Holdings.HoldingsOf(r.Context(), tenant.ID(effTenant), member)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: handover summary", "err", err)
			writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		writeJSON(w, http.StatusOK, HandoverSummaryResponse{AssigneeMembershipID: member, LeadsByStage: h.LeadsByStage, PendingReminders: h.PendingReminders})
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
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req BulkAssignLeadsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		cmd, bad := bulkCommand(req, tid, c.MembershipID)
		if bad != nil {
			writeError(w, http.StatusBadRequest, bad.code, bad.message)
			return
		}
		ls, err := resolveScope(r.Context(), a)
		if err != nil {
			log.ErrorContext(r.Context(), "crm: lead scope unresolved", "err", err)
			writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		if cmd.FromAssignee != "" && !ls.Allows(cmd.FromAssignee) {
			writeError(w, http.StatusForbidden, errCodeForbidden, "from_assignee_membership_id is outside your scope")
			return
		}
		if cmd.Reason == "" {
			writeError(w, http.StatusUnprocessableEntity, errCodeReasonRequired, "reason is required for a bulk transfer")
			return
		}
		cmd.OnlyAssignedTo = scopeAssignees(ls)
		cmd.EligibleAssignee = assigneeEligibility(a, ls, tid)

		out, err := a.Commands.BulkAssignLeads.Handle(r.Context(), cmd)
		switch {
		case errors.Is(err, command.ErrAssigneeNotEligible):
			writeError(w, http.StatusUnprocessableEntity, errCodeAssigneeNotEligible, "the new assignee must be an active member inside your scope")
			return
		case errors.Is(err, command.ErrBulkSelection):
			writeError(w, http.StatusBadRequest, errCodeInvalidSelection, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "crm: bulk assign leads", "err", err)
			writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		resp := BulkAssignLeadsResponse{BatchID: out.BatchID, Assigned: out.Assigned, Skipped: make([]BulkAssignSkipped, 0, len(out.Skipped)), Remaining: out.Remaining}
		for _, s := range out.Skipped {
			resp.Skipped = append(resp.Skipped, BulkAssignSkipped{LeadID: s.LeadID.String(), Code: s.Code})
		}
		writeJSON(w, http.StatusOK, resp)
	})
}
