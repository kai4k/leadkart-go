// Package ports is global record search's HTTP surface.
//
//	GET /api/v1/search/records?q=&limit=
//
// The route needs a member of a company (an operator: a company scope) who may read at least one kind
// of record; every group carries the permission of its own app, and a group the caller may not see is
// absent.
package ports

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/search/app/query"
)

const (
	errCodeQueryTooShort   = "search_query_too_short"
	errCodeQueryTooLong    = "search_query_too_long"
	errCodeInvalidPageSize = "invalid_page_size"
	errCodeScopeRequired   = "company_scope_required"
	errCodeUnauthenticated = "unauthenticated"
	errCodeInternalError   = "internal_error"

	minQueryChars, maxQueryChars = 2, 100
	defaultLimit, maxLimit       = 5, 10
)

// AddRoutes registers record search over the modules' searches.
func AddRoutes(mux *http.ServeMux, log *slog.Logger, groups []query.Group, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	h := query.NewRecordsHandler(groups, func(ctx context.Context, kind string, err error) {
		log.WarnContext(ctx, "record search: group left out", "kind", kind, "err", err)
	})
	p := permission.IdentityPermissions
	anyRecord := authn.RequireAnyPermission(verifier, stampValidator,
		p.Crm.Leads.Read, p.Orders.Quotations.Read, p.Orders.Orders.Read, p.Orders.Invoices.Read, p.Orders.Payments.Read,
		p.Inventory.Catalog.Read, p.Inventory.Catalog.Manage, p.Inventory.Stock.Read, p.Inventory.Stock.Manage,
		p.Purchase.Suppliers.Read)
	mux.Handle("GET /api/v1/search/records", anyRecord(handleRecords(h)))
}

func handleRecords(h query.RecordsHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		tenantID, ok := authn.EffectiveTenantID(ctx)
		claims, signedIn := authn.ClaimsFromContext(ctx)
		if !ok || !signedIn {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		// An operator's own tenant holds no company records: search needs a company scope.
		if authn.IsPlatformOperator(claims) && claims.TenantID == tenantID {
			httpanswer.WriteProblem(w, http.StatusForbidden, errCodeScopeRequired, "open a company to search its records")
			return
		}
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		switch n := utf8.RuneCountInString(q); {
		case n < minQueryChars:
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeQueryTooShort, "q: at least 2 characters")
			return
		case n > maxQueryChars:
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeQueryTooLong, "q: at most 100 characters")
			return
		}
		limit := defaultLimit
		if raw := r.URL.Query().Get("limit"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > maxLimit {
				httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidPageSize, "limit: 1 to 10")
				return
			}
			limit = n
		}
		out, err := h.Handle(ctx, query.RecordsQuery{
			TenantID: tenancy.ID(tenantID), Q: q, Limit: limit,
			Holds: func(name string) bool { return authn.Satisfies(ctx, name) },
		})
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, toDTO(out))
	})
}
