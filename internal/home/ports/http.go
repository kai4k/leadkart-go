// Package ports is the Home summary's HTTP surface (web contract A-1).
//
//	GET /api/v1/home/summary?kind=owner|office|rep|accounts
//
// The route needs a signed-in member of a company and nothing more: every widget
// carries the permission of its own app, and a widget the caller may not see is
// absent from the answer (never null, never a placeholder).
package ports

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

const (
	errCodeInvalidKind     = "invalid_kind"
	errCodeUnauthenticated = "unauthenticated"
	errCodeInternalError   = "internal_error"
)

// AddRoutes registers the Home summary. team reads the reporting tree for the team
// scope; the handler is built by the composition root.
func AddRoutes(mux *http.ServeMux, log *slog.Logger, h query.SummaryHandler, team leadscope.TeamReader, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	// The route needs at least one permission some widget needs; each widget then checks
	// its own. A member who holds none has no Home widget to show and is told 403.
	p := permission.IdentityPermissions
	anyWidget := authn.RequireAnyPermission(verifier, stampValidator,
		p.Orders.Orders.ReadAll, p.Orders.Orders.Read, p.Orders.Invoices.Read, p.Orders.Payments.Read,
		p.Users.View, p.Inventory.Stock.Read, p.Inventory.Catalog.Read, p.Dispatch.ConsignmentNotes.Read,
		p.Crm.Leads.Read, p.Roles.Approve)
	mux.Handle("GET /api/v1/home/summary", anyWidget(handleSummary(log, h, team)))
}

func handleSummary(log *slog.Logger, h query.SummaryHandler, team leadscope.TeamReader) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenantID, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		kind, err := query.ParseKind(r.URL.Query().Get("kind"))
		if err != nil {
			writeError(w, http.StatusBadRequest, errCodeInvalidKind, "kind must be owner, office, rep or accounts")
			return
		}
		p := permission.IdentityPermissions.Orders.Orders
		scope, err := authn.ResolveLeadScope(r.Context(), team, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
		if err != nil {
			internal(w, log, r, "resolve scope", err)
			return
		}
		claims, _ := authn.ClaimsFromContext(r.Context())
		has := func(name string) bool { return authn.Satisfies(r.Context(), name) }
		s, err := h.Handle(r.Context(), query.Query{
			TenantID: tenancy.ID(tenantID), MembershipID: claims.MembershipID, Kind: kind, Has: has, Scope: scope, Tier: tier(scope, has(p.ReadTeam)),
		})
		if err != nil {
			internal(w, log, r, "summary", err)
			return
		}
		writeJSON(w, http.StatusOK, toDTO(s))
	})
}

// tier names the widest scope the caller's orders permissions give them.
func tier(scope leadscope.Scope, readsTeam bool) string {
	switch {
	case scope.Unrestricted():
		return "all"
	case readsTeam:
		return "team"
	default:
		return "own"
	}
}

func internal(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	log.ErrorContext(r.Context(), "home: "+op, "err", err)
	writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
}

type errorResponse struct {
	Type    string `json:"type"`
	Title   string `json:"title"`
	Status  int    `json:"status"`
	Detail  string `json:"detail,omitzero"`
	Error   string `json:"error"`
	Message string `json:"message,omitzero"`
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorResponse{
		Type: "https://leadkart.api/errors/" + code, Title: http.StatusText(status), Status: status,
		Detail: message, Error: code, Message: message,
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
