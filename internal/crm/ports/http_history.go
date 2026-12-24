package ports

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// historyRequest is what the two history reads share: the caller's tenant, the lead (404 when the
// lead is outside the caller's scope, exactly like a missing one), the cursor and the page size.
// ok false means the answer is already written.
func historyRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, list string) (tid tenancy.ID, id crmlead.ID, cursor pagination.Cursor, pageSize int, ok bool) {
	effTenant, ok := authn.EffectiveTenantID(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", pagination.Cursor{}, 0, false
	}
	tid = tenancy.ID(effTenant)
	if id, ok = parseLeadID(w, r); !ok {
		return "", "", pagination.Cursor{}, 0, false
	}
	params := r.URL.Query()
	cursor, err := pagination.Decode(params.Get("cursor"), pagination.BindTenant(list, tid))
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, err.Error())
		return "", "", pagination.Cursor{}, 0, false
	}
	if pageSize, ok = httpanswer.PageSize(w, params.Get("page_size")); !ok {
		return "", "", pagination.Cursor{}, 0, false
	}
	// the lead's scope decides: a lead the caller cannot see is 404, before anything is read
	if _, err := readLeadDto(r.Context(), a, tid, id); err != nil {
		if errors.Is(err, query.ErrLeadNotFound) {
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
		} else {
			log.ErrorContext(r.Context(), "crm: lead scope check", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		}
		return "", "", pagination.Cursor{}, 0, false
	}
	return tid, id, cursor, pageSize, true
}

// handleListLeadAssignments is GET /api/v1/crm/leads/{leadId}/assignments (ADR 0076 section 5.3): the
// lead's assignment history, newest first, every row naming who moved it from whom to whom, when,
// why and in which bulk batch; members who have left stay on the rows.
func handleListLeadAssignments(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, cursor, pageSize, ok := historyRequest(w, r, log, a, pagination.ListCrmAssignmentHistory)
		if !ok {
			return
		}
		page, err := a.Queries.ListAssignmentHistory.Handle(r.Context(), query.ListAssignmentHistoryQuery{TenantID: tid, LeadID: id, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			log.ErrorContext(r.Context(), "crm: list lead assignments", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListLeadAssignmentsResponse{Items: make([]LeadAssignmentDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, LeadAssignmentDto{
				ID: v.ID, LeadID: v.LeadID, PreviousAssignee: v.PreviousAssignee, Assignee: v.Assignee,
				AssignedBy: v.AssignedBy, BySupport: v.BySupport, Reason: v.Reason, BatchID: v.BatchID, AssignedAt: v.AssignedAt,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// handleListLeadReminderAssignments is GET /api/v1/crm/leads/{leadId}/reminder-assignments (ADR 0076
// W7, A2): every move of a pending reminder to the lead's new assignee, newest first, naming who
// moved it from whom to whom, why and in which bulk batch. It follows the lead's scope, because a
// reminder is visible exactly when its lead is.
func handleListLeadReminderAssignments(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, cursor, pageSize, ok := historyRequest(w, r, log, a, pagination.ListCrmReminderAssignments)
		if !ok {
			return
		}
		page, err := a.Queries.ListReminderAssignments.Handle(r.Context(), query.ListReminderAssignmentsQuery{TenantID: tid, LeadID: id, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			log.ErrorContext(r.Context(), "crm: list lead reminder assignments", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListLeadReminderAssignmentsResponse{Items: make([]LeadReminderAssignmentDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, LeadReminderAssignmentDto{
				ID: v.ID, ReminderID: v.ReminderID, LeadID: v.LeadID, PreviousAssignee: v.PreviousAssignee, Assignee: v.Assignee,
				AssignedBy: v.AssignedBy, BySupport: v.BySupport, Reason: v.Reason, BatchID: v.BatchID, AssignedAt: v.AssignedAt,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// handleListLeadClosedReminders is GET /api/v1/crm/leads/{leadId}/closed-reminders: the lead's sent and
// cancelled reminders, newest closed first, beside the pending ones the reminder list returns. It
// follows the lead's scope, because a reminder is visible exactly when its lead is.
func handleListLeadClosedReminders(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, cursor, pageSize, ok := historyRequest(w, r, log, a, pagination.ListCrmClosedReminders)
		if !ok {
			return
		}
		page, err := a.Queries.ListClosedLeadReminders.Handle(r.Context(), query.ListClosedLeadRemindersQuery{TenantID: tid, LeadID: id, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			log.ErrorContext(r.Context(), "crm: list lead closed reminders", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListRemindersResponse{Items: make([]ReminderDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, reminderToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// handleListLeadCalls is GET /api/v1/crm/leads/{leadId}/calls (ADR 0076 section 5.3): the calls
// logged on the lead, newest first, each naming who logged it; members who have left stay on the rows.
func handleListLeadCalls(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, cursor, pageSize, ok := historyRequest(w, r, log, a, pagination.ListCrmCallLogs)
		if !ok {
			return
		}
		page, err := a.Queries.ListCallLogs.Handle(r.Context(), query.ListCallLogsQuery{TenantID: tid, LeadID: id, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			log.ErrorContext(r.Context(), "crm: list lead calls", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListLeadCallsResponse{Items: make([]LeadCallDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, LeadCallDto{
				ID: v.ID, LeadID: v.LeadID, Outcome: v.Outcome, Notes: v.Notes, LoggedBy: v.LoggedBy, LoggedAt: v.LoggedAt,
				CallbackWindowStartAt: v.CallbackWindowStart, CallbackWindowEndAt: v.CallbackWindowEnd,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// handleListLeadHistory is GET /api/v1/crm/leads/{leadId}/history: every audited write that named the
// lead, newest first. The cursor is the company audit feed's, which the rows come from.
func handleListLeadHistory(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, cursor, pageSize, ok := historyRequest(w, r, log, a, pagination.ListIdentityAuditEvents)
		if !ok {
			return
		}
		page, err := a.Queries.ListLeadHistory.Handle(r.Context(), query.ListLeadHistoryQuery{TenantID: tid, LeadID: id, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			log.ErrorContext(r.Context(), "crm: list lead history", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListLeadHistoryResponse{Events: make([]LeadHistoryEventDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Events = append(out.Events, LeadHistoryEventDto{
				ID: v.ID, Action: v.Action, ActorMembershipID: v.ActorMembershipID, ActorName: v.ActorName, ChangedBySupport: v.BySupport,
				CorrelationID: v.CorrelationID, OccurredAt: v.OccurredAt, DurationMs: v.DurationMs, Succeeded: v.Succeeded, Payload: v.Payload,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
