package ports

import (
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// AddCompletenessRoutes registers GET /api/v1/data-completeness (workbook importer Task 12): what the
// company's data misses and what that blocks. It is registered only when wired (h non-nil) and with a
// verifier.
//
// Gate: home.data_completeness.view, which tenant.admin implies (the Company Owner, the Administrator,
// the Office Administrator). LeadKart staff read a company's inside its scope (X-Tenant-Id, reads
// honoured) through the company-view platform permissions (platform.tenants.view or .manage).
func AddCompletenessRoutes(mux *http.ServeMux, log *slog.Logger, h *query.CompletenessHandler, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if h == nil || verifier == nil || stampValidator == nil {
		return
	}
	read := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Home.DataCompleteness.View)
	mux.Handle("GET /api/v1/data-completeness", read(handleDataCompleteness(log, *h)))
}

func handleDataCompleteness(log *slog.Logger, h query.CompletenessHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenantID, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
			return
		}
		v, err := h.Handle(r.Context(), tenancy.ID(tenantID))
		if err != nil {
			internal(w, log, r, "data completeness", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, toCompletenessDTO(v))
	})
}
