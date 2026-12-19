package ports

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// orderScope is the caller's ORDERS lead scope.
func orderScope(ctx context.Context, a app.Application) (leadscope.Scope, error) {
	p := permission.IdentityPermissions.Orders.Orders
	return authn.ResolveLeadScope(ctx, a.LeadTeam, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
}

// orderInScope reports whether the order is visible to the caller under their ORDERS
// lead scope (ADR 0076 N-9: a consignment note has no scope permissions of its own).
// The dispatch and accounts roles hold orders.orders.read_all, so for them the whole
// company is in scope. An unknown order is not in a restricted scope.
func orderInScope(ctx context.Context, a app.Application, tid tenant.ID, orderID string) (bool, error) {
	scope, err := orderScope(ctx, a)
	if err != nil {
		return false, err
	}
	if scope.Unrestricted() {
		return true, nil
	}
	lead, found, err := a.OrderLeads.LeadOfOrder(ctx, tenancy.ID(tid), orderID)
	if err != nil || !found {
		return false, err
	}
	assignee, found, err := a.LeadAssignments.AssigneeOf(ctx, tenancy.ID(tid), lead)
	if err != nil {
		return false, fmt.Errorf("order lead assignee: %w", err)
	}
	return scope.SeesLead(assignee, found), nil
}

// requireNoteInScope is the first step of every write on a note (ADR 0076 W11): the
// note exists and its order is in the caller's scope, else 404
// consignment_note_not_found and the command never runs.
func requireNoteInScope(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id consignmentnote.ID, op string) bool {
	_, err := readNoteDto(r.Context(), a, tid, id)
	switch {
	case err == nil:
		return true
	case errors.Is(err, query.ErrConsignmentNoteNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeConsignmentNoteNotFound, "")
	default:
		log.ErrorContext(r.Context(), "dispatch: "+op+": scope check", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
	return false
}
