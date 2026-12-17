package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// handleCreateReminder is POST /api/v1/crm/leads/{leadId}/reminders.
// Creates a manual reminder against a lead. Gated by crm.leads.manage.
func handleCreateReminder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		leadID, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req CreateReminderRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		assignedTo, ok := authn.CanonicalID(req.AssignedToMembershipID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidMembershipID, "assigned_to_membership_id must be a UUID")
			return
		}
		if req.DueAt.IsZero() {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidDueAt, "due_at is required (RFC 3339)")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		out, err := a.Commands.CreateReminder.Handle(r.Context(), command.CreateReminderCommand{
			TenantID:               tid,
			LeadID:                 leadID,
			AssignedToMembershipID: assignedTo,
			CreatedByMembershipID:  c.MembershipID,
			Type:                   reminder.TypeManual,
			DueAt:                  req.DueAt,
			Notes:                  req.Notes,
			OnlyAssignedTo:         scope,
		})
		switch {
		case errors.Is(err, command.ErrLeadNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
			return
		case errors.Is(err, command.ErrLeadTerminal):
			httpanswer.WriteProblem(w, http.StatusConflict, errCodeLeadTerminal, "a lost lead takes no reminder")
			return
		case errors.Is(err, textlimit.ErrInvalid):
			writeTooLong(w, err)
			return
		case errors.Is(err, reminder.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidDueAt, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "crm: create reminder", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, CreateReminderResponse{ReminderID: out.ReminderID.String()})
	})
}

// handleMarkReminderSent is POST /api/v1/crm/reminders/{reminderId}/sent.
func handleMarkReminderSent(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		id, ok := parseReminderID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		err := a.Commands.MarkReminderSent.Handle(r.Context(), command.MarkReminderSentCommand{
			TenantID: tid, ReminderID: id, MarkedByMembershipID: c.MembershipID,
			OnlyAssignedTo: scope,
		})
		mapReminderMutationErr(w, log, r, err, "mark reminder sent")
	})
}

// handleCancelReminder is POST /api/v1/crm/reminders/{reminderId}/cancel.
func handleCancelReminder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		id, ok := parseReminderID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req CancelReminderRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		// a blank reason is the domain's 422, answered after the scope check (404 first, ADR 0076 W2)
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		err := a.Commands.CancelReminder.Handle(r.Context(), command.CancelReminderCommand{
			TenantID: tid, ReminderID: id, CancelledByMembershipID: c.MembershipID, Reason: req.Reason,
			OnlyAssignedTo: scope,
		})
		mapReminderMutationErr(w, log, r, err, "cancel reminder")
	})
}

// ----- Helpers --------------------------------------------------------------

func parseReminderID(w http.ResponseWriter, r *http.Request) (reminder.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("reminderId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidReminderID, "reminderId path parameter must be a UUID")
		return "", false
	}
	return reminder.ID(id), true
}

func mapReminderMutationErr(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, command.ErrReminderNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeReminderNotFound, "")
	case errors.Is(err, command.ErrReminderTerminal):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeReminderTerminal, "")
	case errors.Is(err, textlimit.ErrInvalid):
		writeTooLong(w, err)
	case errors.Is(err, reminder.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeReasonRequired, err.Error())
	default:
		log.ErrorContext(r.Context(), "crm: "+op, "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
}

func reminderToDto(v query.ReminderView) ReminderDto {
	return ReminderDto{
		ID:                       v.ID,
		TenantID:                 v.TenantID,
		LeadID:                   v.LeadID,
		AssignedToMembershipID:   v.AssignedToMembershipID,
		ResponsibleMembershipID:  v.ResponsibleMembershipID,
		CreatedByMembershipID:    v.CreatedByMembershipID,
		SourceCallLogID:          v.SourceCallLogID,
		Type:                     v.Type,
		State:                    v.State,
		DueAt:                    v.DueAt,
		Notes:                    v.Notes,
		SentAt:                   v.SentAt,
		MarkedSentByMembershipID: v.MarkedSentByMembershipID,
		CancelledAt:              v.CancelledAt,
		CancelledByMembershipID:  v.CancelledByMembershipID,
		CancelReason:             v.CancelReason,
		CreatedAt:                v.CreatedAt,
		LeadName:                 v.LeadName,
		LeadPhoneE164:            v.LeadPhoneE164,
		LeadCity:                 v.LeadCity,
	}
}

// handleRescheduleReminder is POST /api/v1/crm/reminders/{reminderId}/reschedule: a pending reminder moves to a later
// time (its due notice re-arms) and the answer is the reminder as its row in the follow-ups list (ADR 0074).
func handleRescheduleReminder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		id, ok := parseReminderID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req RescheduleReminderRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		// a missing due_at is the domain's 422 too, answered after the scope check (404 first, ADR 0075)
		err := a.Commands.RescheduleReminder.Handle(r.Context(), command.RescheduleReminderCommand{
			TenantID: tid, ReminderID: id, RescheduledByMembershipID: c.MembershipID, DueAt: req.DueAt, Notes: req.Notes,
			OnlyAssignedTo: scope,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[ReminderDto]{
			Log: log, What: "crm: read reminder after reschedule", Status: http.StatusOK, Err: err,
			MapErr: func(w http.ResponseWriter, err error) { mapRescheduleErr(w, log, r, err) },
			MayRead: func(ctx context.Context) bool {
				return authn.Satisfies(ctx, permission.IdentityPermissions.Crm.Leads.Read)
			},
			Read: func(ctx context.Context) (ReminderDto, error) {
				v, err := a.Queries.GetFollowUp.Handle(ctx, query.GetFollowUpQuery{TenantID: tid, ReminderID: id, OnlyAssignedTo: scope})
				return reminderToDto(v), err
			},
			Hidden:    func(err error) bool { return errors.Is(err, query.ErrFollowUpNotFound) },
			WriteJSON: httpanswer.WriteJSON,
		})
	})
}

func mapRescheduleErr(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case errors.Is(err, command.ErrReminderNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeReminderNotFound, "")
	case errors.Is(err, command.ErrReminderNotPending):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeReminderNotPending, "")
	case errors.Is(err, reminder.ErrDueInPast):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeDueInPast, "due_at must be after now")
	case errors.Is(err, textlimit.ErrInvalid):
		writeTooLong(w, err)
	case errors.Is(err, reminder.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidDueAt, err.Error())
	default:
		log.ErrorContext(r.Context(), "crm: reschedule reminder", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
}
