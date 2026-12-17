package ports

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// handleBrowseMarketplace pages the leads the caller's company may still buy. It is a read: an operator's X-Tenant-Id reads
// the scoped company's view. The quote follows the company's account (read once per request) and the page carries the
// account's block once.
func handleBrowseMarketplace(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		sort, err := marketplaceLeadsSpec.ParseSortQuery(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		filter, err := parseBrowseFilter(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		cursor, err := pagination.DecodeFor(q.Get("cursor"), sort.Sort.String(), sort.Kind)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		pageSize, ok := parsePageSize(w, r)
		if !ok {
			return
		}
		tenant, ok := authn.EffectiveTenantID(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		account, err := a.Queries.GetLeadAccount.Handle(r.Context(), query.GetLeadAccountQuery{TenantID: leadaccount.TenantID(tenant)})
		if err != nil {
			log.ErrorContext(r.Context(), "browse marketplace: read the account failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		page, err := a.Queries.BrowseMarketplace.Handle(r.Context(), query.BrowseMarketplaceQuery{
			TenantID: platformlead.TenantID(tenant), Sort: sort.Sort, Filter: filter, Cursor: cursor, PageSize: pageSize,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "browse marketplace failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := BrowseMarketplaceResponse{
			Items: make([]MarketplaceLeadDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor,
			Sort: sort.Sort.String(), AccountBlock: nullable(account.Blocked),
		}
		for _, l := range page.Items {
			out.Items = append(out.Items, marketplaceLeadDto(l, account.Mode))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// handleGetMarketplaceLead is one lead in full. A lead the company may not see (unlisted, or sold out and not its own) is
// 404 lead_not_found: it never learns which.
func handleGetMarketplaceLead(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := authn.CanonicalID(r.PathValue("leadId"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidLeadID, "leadId must be a UUID")
			return
		}
		tenant, only, ok := readScope(w, r)
		if !ok {
			return
		}
		d, err := a.Queries.GetMarketplaceLead.Handle(r.Context(), query.GetMarketplaceLeadQuery{TenantID: tenant, LeadID: platformlead.ID(id)})
		switch {
		case errors.Is(err, platformlead.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeLeadNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "get marketplace lead failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		account, err := a.Queries.GetLeadAccount.Handle(r.Context(), query.GetLeadAccountQuery{TenantID: leadaccount.TenantID(tenant)})
		if err != nil {
			log.ErrorContext(r.Context(), "get marketplace lead: read the account failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		quote := query.QuoteFor(account.Mode, d.Lead.PriceNowPaisa)
		out := MarketplaceLeadDetailDto{
			MarketplaceLeadDto: marketplaceLeadDto(d.Lead, account.Mode), PublicNote: d.PublicNote, ConsentRecorded: d.ConsentRecorded,
			VerificationCalls: make([]VerificationCallItemDto, 0, len(d.Calls)),
			QuoteBreakdown: QuoteBreakdownDto{
				BasePaisa: d.BasePaisa, VolumeDiscountBps: d.VolumeDiscountBps(), ListPricePaisa: quote.ListPricePaisa,
				PricingMode: quote.PricingMode, AmountPaisa: quote.AmountPaisa,
			},
			Owned: d.PurchaseID != "",
		}
		for _, c := range d.Calls {
			out.VerificationCalls = append(out.VerificationCalls, VerificationCallItemDto{At: c.At.UTC(), Outcome: c.Outcome})
		}
		if out.Owned {
			// the purchase as the caller may read it: another member's purchase is the company's, not theirs to read
			switch p, err := readPurchaseDto(r.Context(), a, tenant, platformlead.PurchaseID(d.PurchaseID), only); {
			case err == nil:
				out.Purchase = &p
			case !errors.Is(err, platformlead.ErrPurchaseNotFound):
				log.ErrorContext(r.Context(), "get marketplace lead: read the purchase failed", "err", err)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
				return
			}
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func marketplaceLeadDto(l query.MarketplaceLead, mode string) MarketplaceLeadDto {
	quote := query.QuoteFor(mode, l.PriceNowPaisa)
	return MarketplaceLeadDto{
		ID: l.ID, MaskedName: l.MaskedName, City: l.City, District: l.District, State: l.State, PincodeMasked: l.MaskedPincode,
		BusinessType: l.BusinessType, MedicineSystem: l.MedicineSystem, ProductRanges: nonNil(l.ProductRanges), DosageForms: nonNil(l.DosageForms),
		OrderValue: l.OrderValue, BuyTimeline: l.BuyTimeline, HasDrugLicence: l.HasDrugLicence, HasGst: l.HasGst, GstVerified: l.GstVerified,
		Tier: l.Tier, Quote: QuoteDto{PricingMode: quote.PricingMode, AmountPaisa: quote.AmountPaisa, ListPricePaisa: quote.ListPricePaisa},
		Buyers: l.PurchaseCount, SaleLimit: l.SaleLimit, SlotsLeft: l.SlotsLeft(), Exclusive: l.Exclusive(),
		LastVerifiedAt: l.LastVerifiedAt.UTC(), VerifiedVia: l.VerifiedVia,
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// pincodePrefixDigits is the longest pincode prefix a filter takes: as many digits as the masked pincode shows, so a filter
// never confirms a digit the card hides.
const pincodePrefixDigits = 3

// verifiedWithinDays are the windows a company may narrow the browse to.
var verifiedWithinDays = []string{"7", "30", "90"}

// maxSearchTokens is how many words of a search count.
const maxSearchTokens = 5

// parseBrowseFilter reads the browse's filters; a refusal is the list framework's (400 with its code).
func parseBrowseFilter(q url.Values) (query.MarketplaceFilter, error) {
	s := marketplaceLeadsSpec
	var f query.MarketplaceFilter
	var err error
	short := func(v string) bool { return len(v) <= 100 }
	for _, m := range []struct {
		key   string
		into  *[]string
		valid func(string) bool
	}{
		{"state", &f.States, short}, {"district", &f.Districts, short}, {"city", &f.Cities, short},
		{"pincode_prefix", &f.PincodePrefixes, isPincodePrefix},
		{"business_type", &f.BusinessTypes, func(v string) bool { return leadform.BusinessType(v).IsValid() }},
		{"medicine_system", &f.MedicineSystems, func(v string) bool { return leadform.MedicineSystem(v).IsValid() }},
		{"order_value", &f.OrderValues, func(v string) bool { return leadform.OrderValue(v).IsValid() }},
		{"buy_timeline", &f.BuyTimelines, func(v string) bool { return leadform.BuyTimeline(v).IsValid() }},
		{"tier", &f.Tiers, func(v string) bool { return platformlead.Tier(v).IsValid() }},
		{"product_ranges", &f.ProductRanges, short}, {"dosage_forms", &f.DosageForms, short},
	} {
		if *m.into, err = s.Multi(q, m.key, m.valid); err != nil {
			return f, err
		}
	}
	for _, b := range []struct {
		key  string
		into **bool
	}{{"has_drug_licence", &f.HasDrugLicence}, {"has_gst", &f.HasGst}, {"gst_verified", &f.GstVerified}, {"exclusive", &f.Exclusive}} {
		on, err := s.Flag(q, b.key)
		if err != nil {
			return f, err
		}
		if on {
			*b.into = &on
		}
	}
	price, err := s.ParseAmountRange(q, "price")
	if err != nil {
		return f, err
	}
	f.PriceMinPaisa, f.PriceMaxPaisa = price.Min, price.Max
	if f.VerifiedWithinDays, err = oneInt(s, q, "verified_within_days", func(v string) bool { return slices.Contains(verifiedWithinDays, v) }); err != nil {
		return f, err
	}
	if f.SlotsMin, err = oneInt(s, q, "slots_min", func(v string) bool { n, e := strconv.Atoi(v); return e == nil && n >= 1 && n <= 1_000_000 }); err != nil {
		return f, err
	}
	raw, err := s.PrefixQuery(q, "q", 2, 100)
	if err != nil {
		return f, err
	}
	f.Q = searchTokens(raw)
	return f, nil
}

// isPincodePrefix is the digits a pincode filter takes: exactly what the masked pincode shows.
func isPincodePrefix(v string) bool {
	return len(v) == pincodePrefixDigits && strings.Trim(v, "0123456789") == ""
}

// oneInt reads a filter that takes one whole number (nil when off); a second value is refused.
func oneInt(s *listquery.ListSpec, q url.Values, key string, valid func(string) bool) (*int, error) {
	vals, err := s.Multi(q, key, valid)
	switch {
	case err != nil:
		return nil, err
	case len(vals) == 0:
		return nil, nil //nolint:nilnil // the filter is off
	case len(vals) > 1:
		return nil, &listquery.Error{Code: listquery.CodeInvalidFilter, Detail: key + ": one value"}
	}
	n, _ := strconv.Atoi(vals[0])
	return &n, nil
}

// searchTokens are the words of a search, lower-cased and cut to letters and digits (so no LIKE wildcard reaches the
// statement), at most maxSearchTokens of them. They are matched against the lead's search tokens: city, district, state
// and product ranges, all of them shown on the card, never the name, mobile or any tax number.
func searchTokens(raw string) []string {
	var out []string
	for w := range strings.FieldsSeq(strings.ToLower(raw)) {
		w = strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return -1
		}, w)
		if w != "" && len(out) < maxSearchTokens {
			out = append(out, w)
		}
	}
	return out
}
