package ports

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// Refusal codes of the catalogue.
const (
	ErrCodeLimitBelowBuyers = "limit_below_buyers"
	ErrCodeAlreadyUnlisted  = "already_unlisted"
	ErrCodeAlreadyListed    = "already_listed"
	ErrCodeTierNotFound     = "tier_not_found"
)

// AddCatalogueRoutes registers the staff's catalogue (platform plane, never a company's scope):
//
//	GET  /api/v1/platform/catalogue/leads                       page of leads (platform.marketplace_catalogue.manage)
//	GET  /api/v1/platform/catalogue/leads/{id}                  one lead, with the companies that bought it
//	PATCH /api/v1/platform/catalogue/leads/{id}                 change its tier, limit, price, GST check or note
//	POST /api/v1/platform/catalogue/leads/{id}/unlist | relist | reverifications
//	GET  /api/v1/platform/catalogue/tiers                       the tiers (the catalogue's or the verifiers' permission)
//	PUT  /api/v1/platform/catalogue/tiers/{code}                set a tier's defaults (the catalogue's permission)
//	GET, PUT /api/v1/platform/catalogue/discount-rules           the volume discount (the catalogue's permission)
func AddCatalogueRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	perms := permission.IdentityPermissions
	manage := authn.RequirePlatformGate(verifier, stampValidator)(perms.PlatformMarketplaceCatalogue.Manage)
	// verifiers read the tier defaults for Verify and Approve (design call 29): the catalogue's permission or the supply console's
	platformOnly := authn.RequirePlatform(verifier, stampValidator)
	anyOf := authn.RequireAnyPermission(verifier, stampValidator, perms.PlatformMarketplaceCatalogue.Manage, perms.PlatformUnverifiedContacts.Manage)
	mux.Handle("GET /api/v1/platform/catalogue/leads", authn.RejectTenantScope(manage(handleListCatalogue(log, a))))
	mux.Handle("GET /api/v1/platform/catalogue/leads/{id}", authn.RejectTenantScope(manage(handleGetCatalogueLead(log, a))))
	mux.Handle("PATCH /api/v1/platform/catalogue/leads/{id}", authn.RejectTenantScope(manage(handleEditListing(log, a))))
	mux.Handle("POST /api/v1/platform/catalogue/leads/{id}/unlist", authn.RejectTenantScope(manage(handleUnlistLead(log, a))))
	mux.Handle("POST /api/v1/platform/catalogue/leads/{id}/relist", authn.RejectTenantScope(manage(handleRelistLead(log, a))))
	mux.Handle("POST /api/v1/platform/catalogue/leads/{id}/reverifications", authn.RejectTenantScope(manage(handleReverify(log, a))))
	mux.Handle("GET /api/v1/platform/catalogue/tiers", authn.RejectTenantScope(platformOnly(anyOf(handleTiers(log, a)))))
	mux.Handle("PUT /api/v1/platform/catalogue/tiers/{tierId}", authn.RejectTenantScope(manage(handleSetTier(log, a))))
	mux.Handle("GET /api/v1/platform/catalogue/discount-rules", authn.RejectTenantScope(manage(handleDiscountRule(log, a))))
	mux.Handle("PUT /api/v1/platform/catalogue/discount-rules", authn.RejectTenantScope(manage(handleSetDiscountRule(log, a))))
}

func handleListCatalogue(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		sort, err := cataloguesSpec.ParseSortQuery(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		filter, err := parseCatalogueFilter(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		cursor, ok := decodeListCursor(w, r, log, q, pagination.BindPlatform(pagination.ListPlatformCatalogueLeads), sort)
		if !ok {
			return
		}
		pageSize, ok := parsePageSize(w, r)
		if !ok {
			return
		}
		page, err := a.Queries.ListCatalogue.Handle(r.Context(), query.ListCatalogueQuery{Sort: sort.Sort, Filter: filter, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		out := ListCatalogueResponse{Items: make([]CatalogueLeadDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: sort.Sort.String()}
		for _, l := range page.Items {
			out.Items = append(out.Items, catalogueLeadDto(l))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// parseCatalogueFilter reads the catalogue's filters; a value the list does not filter by is 400. The search is a mobile number
// (ten digits, exact) or the words of a lead's place and products.
func parseCatalogueFilter(q url.Values) (query.CatalogueFilter, error) {
	s := cataloguesSpec
	var f query.CatalogueFilter
	var err error
	if f.ListingStates, err = s.Multi(q, "listing_state", func(v string) bool {
		return platformlead.ListingState(v) == platformlead.Listed || platformlead.ListingState(v) == platformlead.Unlisted
	}); err != nil {
		return f, err
	}
	avail, err := s.Multi(q, "availability", func(v string) bool { return v == "open" || v == "sold_out" })
	if err != nil {
		return f, err
	}
	if len(avail) == 1 {
		open := avail[0] == "open"
		f.Open = &open
	}
	if f.Tiers, err = s.Multi(q, "tier", func(v string) bool { return platformlead.Tier(v).IsValid() }); err != nil {
		return f, err
	}
	if f.VerifiedVias, err = s.Multi(q, "verified_via", func(v string) bool {
		return platformlead.VerifiedVia(v) == platformlead.ViaCall || platformlead.VerifiedVia(v) == platformlead.ViaBatch
	}); err != nil {
		return f, err
	}
	gst, err := s.Flag(q, "gst_verified")
	if err != nil {
		return f, err
	}
	if gst {
		f.GstVerified = &gst
	}
	dates, err := s.ParseDateRange(q, "verified")
	if err != nil {
		return f, err
	}
	f.From, f.To = istInstants(dates)
	raw, err := s.PrefixQuery(q, "q", 2, 100)
	if err != nil {
		return f, err
	}
	if p, perr := listquery.ParsePhone(raw); perr == nil && p.Exact {
		f.Mobile = "+91" + p.Digits
	} else {
		f.Q = searchTokens(raw)
	}
	return f, nil
}

func handleGetCatalogueLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidLeadID)
		if !ok {
			return
		}
		d, err := readCatalogueLeadDto(r.Context(), a, platformlead.ID(id))
		if err != nil {
			catalogueFault(w, r, log, "get catalogue lead", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, d)
	})
}

// readCatalogueLeadDto is the one loader of the catalogue lead resource: the GET answers it, so does every write.
func readCatalogueLeadDto(ctx context.Context, a app.Application, id platformlead.ID) (CatalogueLeadDetailDto, error) {
	d, err := a.Queries.GetCatalogueLead.Handle(ctx, query.GetCatalogueLeadQuery{LeadID: id})
	if err != nil {
		return CatalogueLeadDetailDto{}, err
	}
	return catalogueLeadDetailDto(d), nil
}

// catalogueFault answers a refused catalogue read or write, or logs and answers 500 for a fault of the handler's own.
func catalogueFault(w http.ResponseWriter, r *http.Request, log *slog.Logger, what string, err error) {
	switch {
	case errors.Is(err, platformlead.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeLeadNotFound, "")
	case errors.Is(err, platformlead.ErrLimitBelowBuyers):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeLimitBelowBuyers, "the sale limit is below the slots already held")
	case errors.Is(err, command.ErrAlreadyUnlisted):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeAlreadyUnlisted, "the lead is unlisted already")
	case errors.Is(err, command.ErrAlreadyListed):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeAlreadyListed, "the lead is listed already")
	case errors.Is(err, unverifiedcontact.ErrDoNotContact):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeDoNotContact, "the lead's number is marked do-not-contact")
	case errors.Is(err, command.ErrTierNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeTierNotFound, "")
	case httpanswer.WriteInputRefusal(w, err):
	case errors.Is(err, platformlead.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, httpanswer.ErrCodeValidationFailed, err.Error())
	default:
		log.ErrorContext(r.Context(), what+" failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

// answerCatalogueWrite answers a write of a lead as the lead's detail (ADR 0074): 200 with the resource as the GET reads it.
func answerCatalogueWrite(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, id platformlead.ID, what string, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[CatalogueLeadDetailDto]{
		Log: log, What: "read catalogue lead after " + what, Status: http.StatusOK, Err: err, WriteJSON: httpanswer.WriteJSON,
		// the write's gate is the GET's: the route admits only holders of the catalogue permission
		Read:   func(ctx context.Context) (CatalogueLeadDetailDto, error) { return readCatalogueLeadDto(ctx, a, id) },
		MapErr: func(w http.ResponseWriter, err error) { catalogueFault(w, r, log, what, err) },
	})
}

// optionalInt64 is a JSON number that may be absent (leave it), null (clear it) or a value.
type optionalInt64 struct {
	Set   bool
	Value *int64
}

// UnmarshalJSON reads the field as it was sent: a field that is present, null included, is Set.
func (o *optionalInt64) UnmarshalJSON(b []byte) error {
	o.Set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		o.Value = nil
		return nil
	}
	var v int64
	if err := json.Unmarshal(b, &v); err != nil {
		return err //nolint:wrapcheck // a decode error of the body, answered as invalid_body
	}
	o.Value = &v
	return nil
}

// EditListingRequest is the PATCH body: only the fields sent change. price_override_paisa null clears the override.
type EditListingRequest struct {
	Tier               *string       `json:"tier"`
	SaleLimit          *int          `json:"sale_limit"`
	PriceOverridePaisa optionalInt64 `json:"price_override_paisa" swaggertype:"integer"`
	GstVerified        *bool         `json:"gst_verified"`
	PublicNote         *string       `json:"public_note"`
	Reason             string        `json:"reason"`
}

func handleEditListing(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidLeadID)
		if !ok {
			return
		}
		var req EditListingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		cmd := command.EditListingCommand{
			LeadID: platformlead.ID(id), SaleLimit: req.SaleLimit, SetPriceOverride: req.PriceOverridePaisa.Set,
			PriceOverridePaisa: req.PriceOverridePaisa.Value, GstVerified: req.GstVerified, PublicNote: req.PublicNote, Reason: req.Reason,
		}
		if req.Tier != nil {
			t := platformlead.Tier(*req.Tier)
			cmd.Tier = &t
		}
		err := a.Commands.EditListing.Handle(r.Context(), cmd)
		answerCatalogueWrite(w, r, log, a, platformlead.ID(id), "edit listing", err)
	})
}

// StaffReasonRequest is the body of unlist and relist: why.
type StaffReasonRequest struct {
	Reason string `json:"reason"`
}

func handleUnlistLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidLeadID)
		if !ok {
			return
		}
		var req StaffReasonRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.UnlistLead.Handle(r.Context(), command.UnlistLeadCommand{LeadID: platformlead.ID(id), Reason: req.Reason, RefuseIfUnlisted: true})
		answerCatalogueWrite(w, r, log, a, platformlead.ID(id), "unlist lead", err)
	})
}

func handleRelistLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidLeadID)
		if !ok {
			return
		}
		var req StaffReasonRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.RelistLead.Handle(r.Context(), command.RelistLeadCommand{LeadID: platformlead.ID(id), Reason: req.Reason})
		answerCatalogueWrite(w, r, log, a, platformlead.ID(id), "relist lead", err)
	})
}

// ReverifyRequest is the body of a re-verification: whether the contact consented again, and the call's notes.
type ReverifyRequest struct {
	ConsentGiven bool   `json:"consent_given"`
	Notes        string `json:"notes"`
}

func handleReverify(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePathUUID(w, r, "id", ErrCodeInvalidLeadID)
		if !ok {
			return
		}
		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		var req ReverifyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		_, err := a.Commands.ReverifyContact.Handle(r.Context(), command.ReverifyContactCommand{
			LeadID: platformlead.ID(id), ConsentGiven: req.ConsentGiven, Notes: req.Notes, By: unverifiedcontact.MembershipID(membershipID),
		})
		// the lead moves a moment later, by event: the detail read here is the lead as it stands, and the web refetches
		answerCatalogueWrite(w, r, log, a, platformlead.ID(id), "reverify lead", err)
	})
}

func handleTiers(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tiers, err := a.Queries.GetTiers.Handle(r.Context(), query.TiersQuery{})
		if err != nil {
			log.ErrorContext(r.Context(), "list tiers failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := make([]TierDto, 0, len(tiers))
		for _, t := range tiers {
			out = append(out, tierDto(t))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// SetTierRequest is the PUT body: the tier's defaults and why.
type SetTierRequest struct {
	DefaultSaleLimit int    `json:"default_sale_limit"`
	BasePricePaisa   int64  `json:"base_price_paisa"`
	Reason           string `json:"reason"`
}

func handleSetTier(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := r.PathValue("tierId")
		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		var req SetTierRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.SetTier.Handle(r.Context(), command.SetTierCommand{
			Tier: platformlead.Tier(code), DefaultSaleLimit: req.DefaultSaleLimit, BasePricePaisa: req.BasePricePaisa, Reason: req.Reason,
			By: unverifiedcontact.MembershipID(membershipID),
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[TierDto]{
			Log: log, What: "read tier after write", Status: http.StatusOK, Err: err, WriteJSON: httpanswer.WriteJSON,
			Read: func(ctx context.Context) (TierDto, error) {
				tiers, err := a.Queries.GetTiers.Handle(ctx, query.TiersQuery{})
				if err != nil {
					return TierDto{}, err //nolint:wrapcheck // the loader's own answer
				}
				for _, t := range tiers {
					if t.Code == code {
						return tierDto(t), nil
					}
				}
				return TierDto{}, command.ErrTierNotFound
			},
			MapErr: func(w http.ResponseWriter, err error) { catalogueFault(w, r, log, "set tier", err) },
		})
	})
}

// SetDiscountRuleRequest is the PUT body: the volume discount and why.
type SetDiscountRuleRequest struct {
	PerShareBps int    `json:"per_share_bps"`
	CapBps      int    `json:"cap_bps"`
	Reason      string `json:"reason"`
}

// DiscountRuleDto is the volume discount rule, in basis points.
type DiscountRuleDto struct {
	PerShareBps int       `json:"per_share_bps"`
	CapBps      int       `json:"cap_bps"`
	UpdatedAt   time.Time `json:"updated_at"`
	UpdatedBy   *string   `json:"updated_by"`
}

// readDiscountRuleDto is the one loader of the rule: the GET answers it, so does the write.
func readDiscountRuleDto(ctx context.Context, a app.Application) (DiscountRuleDto, error) {
	v, err := a.Queries.GetDiscountRule.Handle(ctx, query.DiscountRuleQuery{})
	if err != nil {
		return DiscountRuleDto{}, err //nolint:wrapcheck // the loader's own answer
	}
	return DiscountRuleDto{PerShareBps: v.PerShareBps, CapBps: v.CapBps, UpdatedAt: v.UpdatedAt.UTC(), UpdatedBy: nullable(v.UpdatedBy)}, nil
}

func handleDiscountRule(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dto, err := readDiscountRuleDto(r.Context(), a)
		if err != nil {
			log.ErrorContext(r.Context(), "read discount rule failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

func handleSetDiscountRule(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		membershipID, ok := membershipIDFromCtx(r)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		var req SetDiscountRuleRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.SetDiscountRule.Handle(r.Context(), command.SetDiscountRuleCommand{
			PerShareBps: req.PerShareBps, CapBps: req.CapBps, Reason: req.Reason, By: unverifiedcontact.MembershipID(membershipID),
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[DiscountRuleDto]{
			Log: log, What: "read discount rule after write", Status: http.StatusOK, Err: err, WriteJSON: httpanswer.WriteJSON,
			Read:   func(ctx context.Context) (DiscountRuleDto, error) { return readDiscountRuleDto(ctx, a) },
			MapErr: func(w http.ResponseWriter, err error) { catalogueFault(w, r, log, "set discount rule", err) },
		})
	})
}

// ----- DTOs ------------------------------------------------------------------

// CatalogueLeadDto is one lead as staff see it, the contact's own details included.
type CatalogueLeadDto struct {
	ID                 string    `json:"id"`
	SourceContactID    string    `json:"source_contact_id"`
	ContactName        string    `json:"contact_name"`
	MobileE164         string    `json:"mobile_e164"`
	Email              string    `json:"email"`
	Pincode            string    `json:"pincode"`
	City               string    `json:"city"`
	District           string    `json:"district"`
	State              string    `json:"state"`
	BusinessType       string    `json:"business_type"`
	MedicineSystem     string    `json:"medicine_system"`
	ProductRanges      []string  `json:"product_ranges"`
	OrderValue         string    `json:"order_value"`
	BuyTimeline        string    `json:"buy_timeline"`
	HasDrugLicence     bool      `json:"has_drug_licence"`
	HasGst             bool      `json:"has_gst"`
	GstVerified        bool      `json:"gst_verified"`
	Tier               string    `json:"tier"`
	SaleLimit          int       `json:"sale_limit"`
	PurchaseCount      int       `json:"purchase_count"`
	SlotsLeft          int       `json:"slots_left"`
	BasePricePaisa     int64     `json:"base_price_paisa"`
	PriceOverridePaisa *int64    `json:"price_override_paisa"`
	CurrentPricePaisa  int64     `json:"current_price_paisa"`
	ListingState       string    `json:"listing_state"`
	UnlistedReason     *string   `json:"unlisted_reason"`
	LastVerifiedAt     time.Time `json:"last_verified_at"`
	VerifiedVia        string    `json:"verified_via"`
	ConsentRecorded    bool      `json:"consent_recorded"`
	PublicNote         string    `json:"public_note"`
	DoNotContact       bool      `json:"do_not_contact"`
}

// LeadBuyerDto is a company that bought a lead.
type LeadBuyerDto struct {
	TenantID       string    `json:"tenant_id"`
	CompanyName    string    `json:"company_name"`
	PurchasedAt    time.Time `json:"purchased_at"`
	State          string    `json:"state"`
	PricingMode    *string   `json:"pricing_mode"`
	AmountPaisa    *int64    `json:"amount_paisa"`
	ListPricePaisa *int64    `json:"list_price_paisa"`
}

// CatalogueLeadDetailDto is a lead with the street, the dosage forms and the companies that bought it.
type CatalogueLeadDetailDto struct {
	CatalogueLeadDto
	Street      string         `json:"street"`
	DosageForms []string       `json:"dosage_forms"`
	Buyers      []LeadBuyerDto `json:"buyers"`
}

// ListCatalogueResponse is a page of the catalogue.
type ListCatalogueResponse struct {
	Items      []CatalogueLeadDto `json:"items"`
	HasMore    bool               `json:"has_more"`
	NextCursor string             `json:"next_cursor,omitzero"`
	Sort       string             `json:"sort"`
}

// TierDto is a tier's defaults.
type TierDto struct {
	Code             string    `json:"code"`
	DefaultSaleLimit int       `json:"default_sale_limit"`
	BasePricePaisa   int64     `json:"base_price_paisa"`
	UpdatedAt        time.Time `json:"updated_at"`
	UpdatedBy        *string   `json:"updated_by"`
}

func tierDto(t query.TierView) TierDto {
	return TierDto{Code: t.Code, DefaultSaleLimit: t.DefaultSaleLimit, BasePricePaisa: t.BasePricePaisa, UpdatedAt: t.UpdatedAt.UTC(), UpdatedBy: nullable(t.UpdatedBy)}
}

func catalogueLeadDto(l query.CatalogueLead) CatalogueLeadDto {
	return CatalogueLeadDto{
		ID: l.ID, SourceContactID: l.SourceContactID, ContactName: l.ContactName, MobileE164: l.MobileE164, Email: l.Email, Pincode: l.Pincode,
		City: l.City, District: l.District, State: l.State, BusinessType: l.BusinessType, MedicineSystem: l.MedicineSystem,
		ProductRanges: nonNil(l.ProductRanges), OrderValue: l.OrderValue, BuyTimeline: l.BuyTimeline, HasDrugLicence: l.HasDrugLicence,
		HasGst: l.HasGst, GstVerified: l.GstVerified, Tier: l.Tier, SaleLimit: l.SaleLimit, PurchaseCount: l.PurchaseCount,
		SlotsLeft: l.SlotsLeft(), BasePricePaisa: l.BasePricePaisa, PriceOverridePaisa: l.PriceOverridePaisa, CurrentPricePaisa: l.CurrentPricePaisa,
		ListingState: l.ListingState, UnlistedReason: nullable(l.UnlistedReason), LastVerifiedAt: l.LastVerifiedAt.UTC(), VerifiedVia: l.VerifiedVia,
		ConsentRecorded: l.ConsentRecorded, PublicNote: l.PublicNote, DoNotContact: l.DoNotContact,
	}
}

func catalogueLeadDetailDto(d query.CatalogueLeadDetail) CatalogueLeadDetailDto {
	out := CatalogueLeadDetailDto{CatalogueLeadDto: catalogueLeadDto(d.CatalogueLead), Street: d.Street, DosageForms: nonNil(d.DosageForms), Buyers: make([]LeadBuyerDto, 0, len(d.Buyers))}
	for _, b := range d.Buyers {
		out.Buyers = append(out.Buyers, LeadBuyerDto{
			TenantID: b.TenantID, CompanyName: b.CompanyName, PurchasedAt: b.PurchasedAt.UTC(), State: b.State, PricingMode: nullable(b.PricingMode),
			AmountPaisa: b.AmountPaisa, ListPricePaisa: b.ListPricePaisa,
		})
	}
	return out
}
