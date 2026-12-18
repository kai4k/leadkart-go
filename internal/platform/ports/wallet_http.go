package ports

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// AddWalletRoutes registers the company's lead wallet (tenant plane):
//
//	GET /api/v1/lead-wallet   the allowance and balance (marketplace.wallet.read); an operator's X-Tenant-Id reads the scoped company's
//	GET /api/v1/lead-wallet/entries  the allowance statement: free uses and charges, never a declined request (marketplace.wallet.read)
func AddWalletRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	read := authn.RequirePermission(verifier, stampValidator, permission.IdentityPermissions.Marketplace.Wallet.Read)
	mux.Handle("GET /api/v1/lead-wallet", read(handleGetLeadWallet(log, a)))
	mux.Handle("GET /api/v1/lead-wallet/entries", read(handleListWalletEntries(log, a)))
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

// handleListWalletEntries pages the company's allowance statement (marketplace.wallet.read): the free uses and the charges, a
// declined request never. An operator's X-Tenant-Id reads the scoped company's.
func handleListWalletEntries(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		s := walletEntriesSpec
		sort, err := s.ParseSortQuery(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		var f query.WalletEntryFilter
		if f.Kinds, err = s.Multi(q, "kind", func(v string) bool {
			return v == string(leadaccount.EntryComplimentaryUse) || v == string(leadaccount.EntryCharge)
		}); err != nil {
			listFault(w, r, log, err)
			return
		}
		dates, err := s.ParseDateRange(q, "at")
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		f.From, f.To = istInstants(dates)
		tenantID, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		cursor, err := pagination.DecodeBound(q.Get("cursor"), query.WalletEntriesCursorBind(leadaccount.TenantID(tenantID)), sort.Sort.String(), sort.Kind)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		pageSize, ok := parsePageSize(w, r)
		if !ok {
			return
		}
		page, err := a.Queries.ListWalletEntries.Handle(r.Context(), query.ListWalletEntriesQuery{
			TenantID: leadaccount.TenantID(tenantID), Sort: sort.Sort, Filter: f, Cursor: cursor, PageSize: pageSize,
		})
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		out := ListWalletEntriesResponse{Items: make([]LeadWalletEntryDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: sort.Sort.String()}
		for _, e := range page.Items {
			out.Items = append(out.Items, walletEntryDto(e))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func walletEntryDto(e query.WalletEntry) LeadWalletEntryDto {
	d := LeadWalletEntryDto{
		ID: e.ID, Kind: e.Kind, PurchaseID: e.PurchaseID, AmountPaisa: e.AmountPaisa, ListPricePaisa: e.ListPricePaisa,
		BalanceAfterPaisa: e.BalanceAfterPaisa, AllowanceUsedAfter: e.AllowanceUsedAfter, At: e.At.UTC(),
	}
	if l := e.Lead; l != nil {
		d.LeadID, d.Lead = &l.ID, &WalletEntryLeadDto{MaskedName: l.MaskedName, City: l.City}
	}
	return d
}
