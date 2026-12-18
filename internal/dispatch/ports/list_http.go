package ports

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// notesScope is the caller's ORDERS lead scope, the rule a consignment note follows (ADR 0076 N-9).
func notesScope(ctx context.Context, a app.Application) (leadscope.Scope, error) {
	p := permission.IdentityPermissions.Orders.Orders
	return authn.ResolveLeadScope(ctx, a.LeadTeam, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
}

// listNotes is GET /api/v1/dispatch/consignment-notes without order_id (C-3): the keyset list of notes,
// newest first, optionally of one status, inside the caller's orders scope.
func listNotes(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenant.ID) {
	q := r.URL.Query()
	cursor, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListDispatchConsignmentNotes, tid)) // the UUID id rule lives in Decode
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, "invalid cursor")
		return
	}
	pageSize, ok := httpanswer.PageSize(w, q.Get("page_size"))
	if !ok {
		return
	}
	status := strings.TrimSpace(q.Get("status"))
	if status != "" {
		if _, err := consignmentnote.ParseStatus(status); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidStatusFilter, "status must be one of pending, dispatching, dispatch_failed, dispatched, in_transit, delivered, failed")
			return
		}
	}
	scope, err := notesScope(r.Context(), a)
	if err != nil {
		log.ErrorContext(r.Context(), "dispatch: list consignment notes: scope", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		return
	}
	page, err := a.Queries.ListConsignmentNotes.Handle(r.Context(), query.ListConsignmentNotesPageQuery{
		TenantID: tid, Cursor: cursor, PageSize: pageSize, Status: status, Scope: scope,
	})
	if err != nil {
		log.ErrorContext(r.Context(), "dispatch: list consignment notes", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		return
	}
	out := ListConsignmentNotesResponse{Items: make([]ConsignmentNoteDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
	for _, v := range page.Items {
		out.Items = append(out.Items, consignmentNoteToDto(v))
	}
	httpanswer.WriteJSON(w, http.StatusOK, out)
}
