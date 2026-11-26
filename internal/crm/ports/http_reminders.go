package ports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// handleCreateReminder is POST /api/v1/crm/leads/{leadId}/reminders.
// Creates a manual reminder against a lead. Gated by crm.leads.manage.
func handleCreateReminder(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		leadID, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req CreateReminderRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		assignedTo, ok := authn.CanonicalID(req.AssignedToMembershipID)
		if !ok {
			writeError(w, http.StatusBadRequest, errCodeInvalidMembershipID, "assigned_to_membership_id must be a UUID")
			return
		}
		if req.DueAt.IsZero() {
			writeError(w, http.StatusUnprocessableEntity, errCodeInvalidDueAt, "due_at is required (RFC 3339)")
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
			writeError(w, http.StatusNotFound, errCodeLeadNotFound, "")
			return
		case errors.Is(err, textlimit.ErrInvalid):
			writeTooLong(w, err)
			return
		case errors.Is(err, reminder.ErrInvalid):
			writeError(w, http.StatusUnprocessableEntity, errCodeInvalidDueAt, err.Error())
			return
		case err != nil:
			log.ErrorContext(r.Context(), "crm: create reminder", "err", err)
			writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		writeJSON(w, http.StatusCreated, CreateReminderResponse{ReminderID: out.ReminderID.String()})
	})
}

// handleListReminders is GET /api/v1/crm/reminders. Cursor-paginated
// pending reminders for the caller's tenant. Callers without
// crm.leads.read_all see only their own assignee bucket per ADR 0060
// + Auth0 read:any canon (mirrors the leads list rule).
func handleListReminders(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		params := r.URL.Query()
		cursor, err := pagination.Decode(params.Get("cursor"))
		if err != nil {
			writeError(w, http.StatusBadRequest, errCodeInvalidCursor, err.Error())
			return
		}
		pageSize := 0
		if raw := strings.TrimSpace(params.Get("page_size")); raw != "" {
			if n, perr := strconv.Atoi(raw); perr == nil {
				pageSize = n
			}
		}
		filter := reminder.PendingFilter{}
		if t := strings.TrimSpace(params.Get("type")); t != "" {
			parsed, perr := reminder.ParseType(t)
			if perr != nil {
				writeError(w, http.StatusBadRequest, errCodeInvalidStage, perr.Error())
				return
			}
			filter.Type = parsed
		}
		if assignee := params.Get("assignee"); assignee != "" {
			canon, ok := authn.CanonicalID(assignee)
			if !ok {
				writeError(w, http.StatusBadRequest, errCodeInvalidMembershipID, "assignee must be a UUID")
				return
			}
			filter.AssigneeMembershipID = canon
		}
		if leadParam := params.Get("lead_id"); leadParam != "" {
			canon, ok := authn.CanonicalID(leadParam)
			if !ok {
				writeError(w, http.StatusBadRequest, errCodeInvalidLeadID, "lead_id must be a UUID")
				return
			}
			filter.LeadID = crmlead.ID(canon)
		}

		selfFilter, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		var remindedIn []string
		var responsibleFor string
		switch strings.TrimSpace(params.Get("responsible")) {
		case "":
		case "me":
			// ADR 0076 L4: until a leaver's lead is reassigned, their reminders reach the nearest
			// active manager: mine, plus those whose custody projection names me (the sweep wrote
			// it; one indexed read, no walk per leaver). The caller's lead scope still applies.
			var rerr error
			if remindedIn, responsibleFor, rerr = responsibleReminded(r.Context(), a, tid, c.MembershipID); rerr != nil {
				log.ErrorContext(r.Context(), "crm: reminders of the leavers I stand in for", "err", rerr)
				writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
				return
			}
		default:
			writeError(w, http.StatusBadRequest, errCodeInvalidResponsible, "responsible must be me")
			return
		}

		// ?assignee= names the member a reminder REMINDS; the list is already narrowed to the
		// reminders on the caller's leads (ADR 0076 V6), so it can only narrow further and there
		// is nothing to probe: no 403.

		page, err := a.Queries.ListPendingReminders.Handle(r.Context(), query.ListPendingRemindersQuery{
			TenantID: tid, Cursor: cursor, PageSize: pageSize, Filter: filter, SelfFilter: selfFilter, RemindedIn: remindedIn, ResponsibleFor: responsibleFor,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "crm: list reminders", "err", err)
			writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListRemindersResponse{
			Items:      make([]ReminderDto, 0, len(page.Items)),
			HasMore:    page.HasMore,
			NextCursor: page.NextCursor,
		}
		for _, rem := range page.Items {
			out.Items = append(out.Items, reminderToDto(rem))
		}
		writeJSON(w, http.StatusOK, out)
	})
}

// handleMarkReminderSent is POST /api/v1/crm/reminders/{reminderId}/sent.
func handleMarkReminderSent(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		id, ok := parseReminderID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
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
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		tid := tenant.ID(effTenant)
		id, ok := parseReminderID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req CancelReminderRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		if strings.TrimSpace(req.Reason) == "" {
			writeError(w, http.StatusUnprocessableEntity, errCodeReasonRequired, "reason is required for cancel")
			return
		}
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

// responsibleReminded is ?responsible=me: the members whose reminders reach the caller (the caller,
// plus a leaver the sweep has not reached yet whose effective manager the caller is) and the
// member the custody projection is read for. A leaver the sweep already reached is served by the
// projection (one indexed read).
func responsibleReminded(ctx context.Context, a app.Application, tid tenant.ID, self string) (remindedIn []string, responsibleFor string, err error) {
	me, ok := authn.CanonicalID(self)
	if !ok {
		me = noAssignee
	}
	ls, err := resolveScope(ctx, a)
	if err != nil {
		return nil, "", err
	}
	extra, err := unsweptStandIns(ctx, a, tid, me, ls)
	if err != nil {
		return nil, "", err
	}
	return append([]string{me}, extra...), me, nil
}

// maxUnsweptPages bounds the discovery of leavers whose custody projection is still empty.
const maxUnsweptPages = 5

// unsweptStandIns answers who, among the leavers in the caller's scope whose pending reminders
// carry no custody projection yet (they left since the last sweep), the caller stands in for: the
// leavers whose effective manager is the caller (ADR 0076 H5, L4). The projection serves every
// other leaver by one indexed read; once the sweep is current this finds no reminder and walks
// nobody, so the live walk costs one query per read, not one per leaver.
func unsweptStandIns(ctx context.Context, a app.Application, tid tenant.ID, me string, scope leadscope.Scope) ([]string, error) {
	if a.Directory == nil {
		return nil, nil
	}
	leavers, err := inactiveInScope(ctx, a, tid, scope)
	if err != nil || len(leavers) == 0 {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	var cursor pagination.Cursor
	for range maxUnsweptPages {
		page, err := a.Queries.ListPendingReminders.Handle(ctx, query.ListPendingRemindersQuery{
			TenantID: tid, Cursor: cursor, PageSize: pagination.MaxPageSize,
			Filter: reminder.PendingFilter{WithoutStandIn: true}, RemindedIn: leavers,
		})
		if err != nil {
			return nil, fmt.Errorf("crm: reminders of unswept leavers: %w", err)
		}
		for _, rem := range page.Items {
			who := rem.AssignedToMembershipID
			if seen[who] {
				continue
			}
			seen[who] = true
			mgr, err := a.Directory.EffectiveManager(ctx, tenancy.ID(tid), who)
			if err != nil {
				return nil, fmt.Errorf("crm: effective manager of %s: %w", who, err)
			}
			if strings.EqualFold(mgr, me) {
				out = append(out, who)
			}
		}
		if !page.HasMore {
			break
		}
		if cursor, err = pagination.Decode(page.NextCursor); err != nil {
			return nil, fmt.Errorf("crm: next page: %w", err)
		}
	}
	return out, nil
}

// ----- Helpers --------------------------------------------------------------

func parseReminderID(w http.ResponseWriter, r *http.Request) (reminder.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("reminderId"))
	if !ok {
		writeError(w, http.StatusBadRequest, errCodeInvalidReminderID, "reminderId path parameter must be a UUID")
		return "", false
	}
	return reminder.ID(id), true
}

func mapReminderMutationErr(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error, op string) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, command.ErrReminderNotFound):
		writeError(w, http.StatusNotFound, errCodeReminderNotFound, "")
	case errors.Is(err, command.ErrReminderTerminal):
		writeError(w, http.StatusConflict, errCodeReminderTerminal, "")
	case errors.Is(err, textlimit.ErrInvalid):
		writeTooLong(w, err)
	case errors.Is(err, reminder.ErrInvalid):
		writeError(w, http.StatusUnprocessableEntity, errCodeReasonRequired, err.Error())
	default:
		log.ErrorContext(r.Context(), "crm: "+op, "err", err)
		writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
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
	}
}
