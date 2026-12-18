package ports

import (
	"encoding/json"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// handleAddLeadNote is POST /api/v1/crm/leads/{leadId}/notes: one note on a lead in the caller's scope, in any
// stage (a lost or converted lead takes notes). A note is never edited or removed: there is no route for it.
func handleAddLeadNote(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		effTenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		id, ok := parseLeadID(w, r)
		if !ok {
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		var req AddLeadNoteRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidBody, "request body is not valid JSON")
			return
		}
		scope, ok := scopeOr500(w, r, log, a)
		if !ok {
			return
		}
		out, err := a.Commands.AddLeadNote.Handle(r.Context(), command.AddLeadNoteCommand{
			TenantID: tenant.ID(effTenant), LeadID: id, Body: req.Body, CreatedByMembershipID: c.MembershipID, OnlyAssignedTo: scope,
		})
		switch {
		case errors.Is(err, command.ErrLeadNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, errCodeLeadNotFound, "")
		case httpanswer.WriteInputRefusal(w, err):
		case errors.Is(err, leadnote.ErrInvalid):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeInvalidBody, err.Error())
		case err != nil:
			log.ErrorContext(r.Context(), "crm: add lead note", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		default:
			httpanswer.WriteJSON(w, http.StatusCreated, AddLeadNoteResponse{ID: out.NoteID.String()})
		}
	})
}

// handleListLeadNotes is GET /api/v1/crm/leads/{leadId}/notes: the lead's notes, newest first, each naming
// who wrote it (a member who has left included). It follows the lead's scope.
func handleListLeadNotes(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, id, cursor, pageSize, ok := historyRequest(w, r, log, a, pagination.ListCrmLeadNotes)
		if !ok {
			return
		}
		page, err := a.Queries.ListLeadNotes.Handle(r.Context(), query.ListLeadNotesQuery{TenantID: tid, LeadID: id, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			log.ErrorContext(r.Context(), "crm: list lead notes", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		out := ListLeadNotesResponse{Items: make([]LeadNoteDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, LeadNoteDto{ID: v.ID, LeadID: v.LeadID, Body: v.Body, CreatedBy: v.CreatedBy, ByName: v.ByName, CreatedAt: v.CreatedAt})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
