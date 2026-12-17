package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// AddMarketplaceRoutes registers the company-side marketplace routes (tenant plane, design call 3):
//
//	GET  /api/v1/marketplace/leads       browse        (marketplace.leads.browse)
//	POST /api/v1/marketplace/purchases   buy a lead    (marketplace.leads.purchase; refuses operator scope)
//	GET  /api/v1/marketplace/purchases/{purchaseId}  read a purchase (marketplace.purchases.read, or marketplace.leads.purchase for one's own)
//	POST /api/v1/marketplace/purchases/{purchaseId}/retry  try again on a pending purchase (marketplace.leads.purchase; refuses operator scope)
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
	readPurchase := authn.RequireAnyPermission(verifier, stampValidator, p.Purchases.Read, p.Leads.Purchase)
	mux.Handle("GET /api/v1/marketplace/leads", browse(handleBrowseMarketplace(log, a)))
	mux.Handle("POST /api/v1/marketplace/purchases", authn.RejectTenantScope(purchase(handleRequestPurchase(log, a))))
	mux.Handle("GET /api/v1/marketplace/purchases/{purchaseId}", readPurchase(handleGetPurchase(log, a)))
	mux.Handle("POST /api/v1/marketplace/purchases/{purchaseId}/retry", authn.RejectTenantScope(purchase(handleRetryPurchase(log, a))))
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

// handleRequestPurchase starts the purchase saga: the early refusals are courtesy reads (no lock), the request itself
// takes a slot on the lead in one transaction, and the account answers in its own (ADR 0086). A write answers the resource
// when the caller may read it: 201 with the pending purchase, 201 {id} when not.
func handleRequestPurchase(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RequestPurchaseBody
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
		membershipID, mok := membershipIDFromCtx(r)
		if !ok || !mok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		tenant := platformlead.TenantID(c.TenantID)
		// Courtesy precheck: an account that cannot buy is told so before a slot is taken. The account's own answer, in the
		// saga, stays the decision (a refusal there is recorded and the purchase fails).
		if code, err := purchaseBlock(r.Context(), a, tenant); err != nil {
			log.ErrorContext(r.Context(), "purchase precheck failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		} else if code != "" {
			httpanswer.WriteProblem(w, http.StatusConflict, code, "this company cannot buy leads now")
			return
		}
		member := unverifiedcontact.MembershipID(membershipID)
		out, err := a.Commands.RequestPurchase.Handle(r.Context(), command.RequestPurchaseCommand{
			PlatformLeadID: platformlead.ID(leadID), TenantID: tenant, MembershipID: member,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[PurchaseDto]{
			Log: log, What: "read purchase after request", Status: http.StatusCreated, CreatedID: out.PurchaseID.String(), Err: err, WriteJSON: httpanswer.WriteJSON,
			Read: func(ctx context.Context) (PurchaseDto, error) {
				return readPurchaseDto(ctx, a, tenant, out.PurchaseID, &member)
			},
			MapErr: func(w http.ResponseWriter, err error) { mapRequestPurchaseError(w, log, r, err) },
		})
	})
}

// purchaseBlock is why the company's account refuses to buy today ("" when nothing blocks): a courtesy read.
func purchaseBlock(ctx context.Context, a app.Application, tenant platformlead.TenantID) (string, error) {
	v, err := a.Queries.GetLeadAccount.Handle(ctx, query.GetLeadAccountQuery{TenantID: leadaccount.TenantID(tenant.String())})
	if err != nil {
		return "", err
	}
	return v.Blocked, nil
}

func mapRequestPurchaseError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case errors.Is(err, command.ErrLeadNotFound), errors.Is(err, platformlead.ErrUnlisted):
		// an unlisted lead is not found: a company never learns what it may not see
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeLeadNotFound, "")
	case errors.Is(err, platformlead.ErrSoldOut):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeLeadSoldOut, "lead has reached its sale limit")
	case errors.Is(err, platformlead.ErrAlreadyOwned):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeAlreadyOwned, "company already purchased this lead")
	case errors.Is(err, platformlead.ErrPurchasePending):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodePurchasePending, "a purchase of this lead is already in progress")
	default:
		log.ErrorContext(r.Context(), "request purchase failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

// purchaseReader resolves who is reading a purchase and what they may read: the company's purchases with
// marketplace.purchases.read, else the caller's own. It writes the refusal itself and reports false.
func purchaseReader(w http.ResponseWriter, r *http.Request) (platformlead.TenantID, platformlead.PurchaseID, *unverifiedcontact.MembershipID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("purchaseId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "purchaseId must be a UUID")
		return "", "", nil, false
	}
	c, ok := authn.ClaimsFromContext(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
		return "", "", nil, false
	}
	var only *unverifiedcontact.MembershipID
	if !slices.Contains(authn.EffectivePermissions(c), permission.IdentityPermissions.Marketplace.Purchases.Read) {
		// a purchaser without the read-all permission reads their own purchases only
		m, mok := membershipIDFromCtx(r)
		if !mok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return "", "", nil, false
		}
		mm := unverifiedcontact.MembershipID(m)
		only = &mm
	}
	// the company the request acts in: an operator scoped by X-Tenant-Id reads that company's purchases, like its wallet
	tenantID, tok := authn.EffectiveTenantID(r.Context())
	if !tok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
		return "", "", nil, false
	}
	return platformlead.TenantID(tenantID), platformlead.PurchaseID(id), only, true
}

func handleGetPurchase(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenant, id, only, ok := purchaseReader(w, r)
		if !ok {
			return
		}
		dto, err := readPurchaseDto(r.Context(), a, tenant, id, only)
		switch {
		case errors.Is(err, platformlead.ErrPurchaseNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePurchaseNotFound, "")
		case err != nil:
			log.ErrorContext(r.Context(), "get purchase failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		default:
			httpanswer.WriteJSON(w, http.StatusOK, dto)
		}
	})
}

// handleRetryPurchase is "Try again" (ADR 0086 section 5): on a pending purchase it restarts the stall clock and re-sends the request by its
// id; on a confirmed purchase it re-publishes it to the CRM only while the CRM link is not recorded. It answers the purchase as the GET
// does. A failed purchase is a 409; one that is not the caller's is a 404.
func handleRetryPurchase(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenant, id, only, ok := purchaseReader(w, r)
		if !ok {
			return
		}
		current, err := readPurchaseDto(r.Context(), a, tenant, id, only)
		if errors.Is(err, platformlead.ErrPurchaseNotFound) {
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePurchaseNotFound, "")
			return
		}
		if err != nil {
			log.ErrorContext(r.Context(), "retry purchase: read failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		err = a.Commands.RetryPurchase.Handle(r.Context(), command.RetryPurchaseCommand{
			PlatformLeadID: platformlead.ID(current.LeadID), PurchaseID: id, TenantID: tenant,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[PurchaseDto]{
			Log: log, What: "read purchase after retry", Status: http.StatusOK, Err: err, WriteJSON: httpanswer.WriteJSON,
			Read: func(ctx context.Context) (PurchaseDto, error) { return readPurchaseDto(ctx, a, tenant, id, only) },
			MapErr: func(w http.ResponseWriter, err error) {
				switch {
				case errors.Is(err, platformlead.ErrPurchaseNotFound):
					httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePurchaseNotFound, "")
				case errors.Is(err, platformlead.ErrPurchaseSettled):
					httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeNotPending, "the purchase has already been answered")
				default:
					log.ErrorContext(r.Context(), "retry purchase failed", "err", err)
					httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
				}
			},
		})
	})
}

// readPurchaseDto is the one loader of the purchase resource: the GET answers it, so does the request.
func readPurchaseDto(ctx context.Context, a app.Application, tenant platformlead.TenantID, id platformlead.PurchaseID, only *unverifiedcontact.MembershipID) (PurchaseDto, error) {
	v, err := a.Queries.GetPurchase.Handle(ctx, query.GetPurchaseQuery{TenantID: tenant, PurchaseID: id, OnlyMember: only})
	if err != nil {
		return PurchaseDto{}, err
	}
	dto := PurchaseDto{
		ID: v.ID, LeadID: v.LeadID, State: v.State, PricingMode: nullable(v.PricingMode), ListPricePaisa: v.ListPricePaisa,
		AmountPaisa: v.AmountPaisa, FailureCode: nullable(v.FailureCode), PurchasedAt: v.PurchasedAt.UTC(),
		ConfirmedAt: v.ConfirmedAt, FailedAt: v.FailedAt, BuyerMembershipID: v.MembershipID,
		CrmLeadID: nullable(v.CrmLeadID), CrmLinkedExisting: v.CrmLinkedExisting, Stalled: v.Stalled,
	}
	if l := v.Lead; l != nil {
		dto.Lead = &PurchaseLeadDto{MaskedName: l.MaskedName, City: l.City, District: l.District, State: l.State, Tier: l.Tier}
	}
	return dto, nil
}

// nullable is a wire null for an empty string.
func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
