package ports

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// AddWalletRoutes registers the company's lead wallet (tenant plane):
//
//	GET /api/v1/lead-wallet   the allowance and balance (marketplace.wallet.read); an operator's X-Tenant-Id reads the scoped company's
func AddWalletRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	read := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Marketplace.Wallet.Read)
	mux.Handle("GET /api/v1/lead-wallet", read(handleGetLeadWallet(log, a)))
}

func handleGetLeadWallet(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The wallet is for the JWT's tenant; an operator scoped via X-Tenant-Id (ADR 0039) reads that company's.
		tenantID, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		v, err := a.Queries.GetLeadAccount.Handle(r.Context(), query.GetLeadAccountQuery{TenantID: leadaccount.TenantID(tenantID)})
		if err != nil {
			log.ErrorContext(r.Context(), "get lead wallet failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, walletResponse(leadaccount.TenantID(tenantID), v))
	})
}

// walletResponse maps the account view to the wire shape.
func walletResponse(tenantID leadaccount.TenantID, v query.LeadAccountView) LeadWalletResponse {
	out := LeadWalletResponse{
		TenantID: tenantID.String(), Mode: v.Mode, AllowanceTotal: v.AllowanceTotal, AllowanceUsed: v.AllowanceUsed,
		AllowanceLeft: v.AllowanceLeft(), DailyCap: v.DailyCap, UsedToday: v.UsedToday, BalancePaisa: v.BalancePaisa,
		CompanyName: v.CompanyName,
	}
	if v.EndsOn != nil {
		s := v.EndsOn.Format(time.DateOnly)
		out.EndsOn = &s
	}
	if v.Blocked != "" {
		out.Block = &v.Blocked
	}
	return out
}
