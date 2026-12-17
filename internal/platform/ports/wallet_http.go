package ports

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadcredit"
)

// AddWalletRoutes registers the company's lead wallet (tenant plane):
//
//	GET /api/v1/lead-wallet   the balance (marketplace.wallet.read); an operator's X-Tenant-Id reads the scoped company's
func AddWalletRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	read := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Marketplace.Wallet.Read)
	mux.Handle("GET /api/v1/lead-wallet", read(handleGetLeadCreditBalance(log, a)))
}

func handleGetLeadCreditBalance(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Balance is for the JWT's tenant. A platform user without
		// impersonation sees the platform tenant's (usually zero) row;
		// per-tenant operator views await a future GET .../tenants/{id}/balance.
		// An operator scoped via X-Tenant-Id (ADR 0039) reads that tenant's row.
		tenantID, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		out, err := a.Queries.GetLeadCreditBalance.Handle(r.Context(), query.GetLeadCreditBalanceQuery{
			TenantID: leadcredit.TenantID(tenantID),
		})
		switch {
		case errors.Is(err, query.ErrCreditRowNotFound):
			// No row yet → 200 + zero balance; row is INSERTed lazily on first topup.
			httpanswer.WriteJSON(w, http.StatusOK, LeadCreditBalanceResponse{
				TenantID: tenantID,
				Balance:  0,
			})
			return
		case err != nil:
			log.ErrorContext(r.Context(), "get lead credit balance failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, LeadCreditBalanceResponse{
			TenantID: out.TenantID,
			Balance:  out.Balance,
		})
	})
}
