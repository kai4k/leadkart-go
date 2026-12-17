package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadcredit"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// AddMarketplaceRoutes registers the company-side marketplace routes (tenant plane, design call 3):
//
//	GET  /api/v1/marketplace/leads       browse        (marketplace.leads.browse)
//	POST /api/v1/marketplace/purchases   buy a lead    (marketplace.leads.purchase; refuses operator scope)
//
// The browse is a read: an operator's X-Tenant-Id reads the scoped company's view, as everywhere on the
// tenant plane. The purchase spends the buyer's own allowance, so it carries no scope and no impersonation.
func AddMarketplaceRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	p := permission.IdentityPermissions.Marketplace
	browse := authn.RequirePermission(verifier, stampValidator, p.Leads.Browse)
	purchase := authn.RequirePermission(verifier, stampValidator, p.Leads.Purchase)
	mux.Handle("GET /api/v1/marketplace/leads", browse(handleBrowseMarketplace(log, a)))
	mux.Handle("POST /api/v1/marketplace/purchases", authn.RejectTenantScope(purchase(handlePurchaseLead(log, a))))
}

func handleBrowseMarketplace(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		filter := platformlead.MarketplaceFilter{
			State:          strings.TrimSpace(q.Get("state")),
			City:           strings.TrimSpace(q.Get("city")),
			District:       strings.TrimSpace(q.Get("district")),
			Pincode:        strings.TrimSpace(q.Get("pincode")),
			BusinessType:   strings.TrimSpace(q.Get("business_type")),
			MedicineSystem: strings.TrimSpace(q.Get("medicine_system")),
			OrderValue:     strings.TrimSpace(q.Get("order_value")),
			BuyTimeline:    strings.TrimSpace(q.Get("buy_timeline")),
			ProductRanges:  parseCSV(q.Get("product_ranges")),
			DosageForms:    parseCSV(q.Get("dosage_forms")),
			HasDrugLicence: parseBoolPtr(q.Get("has_drug_licence")),
			HasGst:         parseBoolPtr(q.Get("has_gst")),
			GstVerified:    parseBoolPtr(q.Get("gst_verified")),
		}
		cursor, err := pagination.Decode(q.Get("cursor"))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "")
			return
		}
		pageSize, ok := parsePageSize(w, r)
		if !ok {
			return
		}

		page, err := a.Queries.BrowseMarketplace.Handle(r.Context(), query.BrowseMarketplaceQuery{
			Filter:   filter,
			Cursor:   cursor,
			PageSize: pageSize,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "browse marketplace failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := BrowseMarketplaceResponse{
			Items:      make([]MarketplaceLeadDto, 0, len(page.Items)),
			HasMore:    page.HasMore,
			NextCursor: page.NextCursor,
		}
		for _, v := range page.Items {
			out.Items = append(out.Items, MarketplaceLeadDto{
				ID:             v.ID,
				ContactName:    v.ContactName,
				City:           v.City,
				District:       v.District,
				State:          v.State,
				Pincode:        v.PinCode,
				HasDrugLicence: v.HasDrugLicence,
				HasGst:         v.HasGst,
				GstVerified:    v.GstVerified,
				HasPan:         v.HasPan,
				BusinessType:   v.BusinessType,
				MedicineSystem: v.MedicineSystem,
				ProductRanges:  v.ProductRanges,
				DosageForms:    v.DosageForms,
				OrderValue:     v.OrderValue,
				BuyTimeline:    v.BuyTimeline,
				VerifiedAt:     v.VerifiedAt,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handlePurchaseLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The price is computed server-side (ADR 0065); the body names only the lead.
		var req PurchaseLeadRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		leadID, ok := authn.CanonicalID(req.LeadID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidLeadID, "lead_id must be a UUID")
			return
		}
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}

		out, err := a.Commands.PurchaseLead.Handle(r.Context(), command.PurchaseLeadCommand{
			PlatformLeadID:         platformlead.ID(leadID),
			PurchasingTenantID:     platformlead.TenantID(c.TenantID),
			PurchasingMembershipID: unverifiedcontact.MembershipID(membershipID),
		})
		switch {
		case errors.Is(err, command.ErrLeadNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeLeadNotFound, "")
			return
		case errors.Is(err, command.ErrLeadSoldOut):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeLeadSoldOut, "lead has reached its sale limit")
			return
		case errors.Is(err, command.ErrLeadAlreadyPurchased):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeLeadAlreadyPurchased, "tenant already purchased this lead")
			return
		case errors.Is(err, command.ErrInsufficientCredits):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeInsufficientCredits,
				"tenant has insufficient lead credits")
			return
		case errors.Is(err, leadcredit.ErrConflict):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeCreditConflict,
				"credit row update conflict; retry")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "purchase lead failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, PurchaseLeadResponse{
			PurchaseID:     out.PurchaseID,
			PlatformLeadID: leadID,
			AmountPaisa:    out.AmountPaisa,
		})
	})
}
