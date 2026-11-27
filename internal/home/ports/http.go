// Package ports is the Home summary's HTTP surface (web contract A-1).
//
//	GET /api/v1/home/summary?kind=owner|office|rep|accounts
//
// The route needs a signed-in member of a company and nothing more (a member who may
// see no widget gets a 200 with none): every widget carries the permission of its own
// app, and a widget the caller may not see is absent from the answer (never null,
// never a placeholder).
package ports

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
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

// ApprovalsFor binds the caller of a request to their own approver queue (built by the
// composition root over Identity's queue, review RG1-I2); nil for a request it cannot bind.
type ApprovalsFor func(r *http.Request) homefacts.ApprovalQueue

// AddRoutes registers the Home summary. team reads the reporting tree for the team
// scope; approvals binds the caller to their approver queue; the handler is built by the
// composition root.
func AddRoutes(mux *http.ServeMux, log *slog.Logger, h query.SummaryHandler, team leadscope.TeamReader, approvals ApprovalsFor, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	// The Home is every member's landing page (web review RW1-I1): the route needs a
	// signed-in member with a fresh session and nothing more, and each widget checks its
	// own permission in the handler (authn.Satisfies). A member who may see no widget
	// gets a 200 with none in it. It is the caller's OWN company's Home: an operator's
	// X-Tenant-Id scope is refused (403 tenant_scope_not_supported), as on the other
	// routes whose authority is decided inline.
	signedIn := authn.RequireFreshStamp(verifier, stampValidator)
	mux.Handle("GET /api/v1/home/summary", authn.RejectTenantScope(signedIn(handleSummary(log, h, team, approvals))))
}

func handleSummary(log *slog.Logger, h query.SummaryHandler, team leadscope.TeamReader, approvals ApprovalsFor) http.Handler {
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
		q := query.Query{
			TenantID: tenancy.ID(tenantID), MembershipID: claims.MembershipID, Kind: kind, Has: has, Scope: scope, Tier: tier(scope, has(p.ReadTeam)),
		}
		if approvals != nil {
			q.Approvals = approvals(r)
		}
		s, err := h.Handle(r.Context(), q)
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
