package ports_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
)

var browseNow = time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)

// browseApp is the platform app with the marketplace read models over a fake the test fills.
func browseApp(t *testing.T) (app.Application, *platformtest.FakeMarketplace, *platformtest.FakeLeadAccountRepository) {
	t.Helper()
	sealPlatformSpecs(t)
	a, _, accounts := buildApp(t)
	m := platformtest.NewFakeMarketplace()
	a.Queries.BrowseMarketplace = query.NewBrowseMarketplaceHandler(m, func() time.Time { return browseNow })
	a.Queries.GetMarketplaceLead = query.NewGetMarketplaceLeadHandler(m)
	return a, m, accounts
}

func browseClaims() []string {
	return []string{permission.IdentityPermissions.Marketplace.Leads.Browse}
}

func sampleLead(id string) query.MarketplaceLead {
	return query.MarketplaceLead{
		ID: id, MaskedName: "R*** S***", MaskedPincode: "411***", City: "Pune", District: "Pune", State: "Maharashtra",
		BusinessType: "PCD", MedicineSystem: "Allopathic", ProductRanges: []string{"Antibiotics"}, OrderValue: "Upto25000",
		BuyTimeline: "Within15Days", HasDrugLicence: true, Tier: "standard", SaleLimit: 6, PurchaseCount: 2, PriceNowPaisa: 45000,
		OrderValueRank: 2, LastVerifiedAt: browseNow.Add(-time.Hour), VerifiedVia: "call",
	}
}

func TestBrowseSpec_OffersExactlyTheFiveSorts(t *testing.T) {
	t.Parallel()
	var got []string
	for _, s := range ports.ListSpecs() {
		if s.Key != "platform.marketplace_leads" {
			continue
		}
		for _, o := range s.Sorts {
			got = append(got, o.Sort.String())
		}
	}
	want := []string{"last_verified_at:desc", "price:asc", "price:desc", "slots:desc", "order_value:desc"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("offered sorts = %v, want %v (the first is the default)", got, want)
	}
}

// A cursor minted for one sort is refused by another: 400 invalid_cursor, never a wrong page.
func TestBrowse_CursorOfAnotherSortIsInvalid(t *testing.T) {
	t.Parallel()
	a, m, _ := browseApp(t)
	m.Leads = []query.MarketplaceLead{sampleLead("01a285f2-17a8-7b55-a0a4-415d907a57fc"), sampleLead("01a285f2-17a8-7b56-a0a4-415d907a57fc")}
	mux := wireMux(t, tenantClaims(browseClaims()), a)

	rec := doRequest(t, mux, "GET", "/api/v1/marketplace/leads?sort=price:asc&page_size=1", nil)
	var page ports.BrowseMarketplaceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK || page.NextCursor == "" {
		t.Fatalf("first page: %d %s (%v), want a next cursor", rec.Code, rec.Body.String(), err)
	}
	for sort, wantOK := range map[string]bool{"price:asc": true, "slots:desc": false, "price:desc": false, "order_value:desc": false} {
		rec := doRequest(t, mux, "GET", "/api/v1/marketplace/leads?sort="+sort+"&cursor="+url.QueryEscape(page.NextCursor), nil)
		if wantOK != (rec.Code == http.StatusOK) || (!wantOK && !strings.Contains(rec.Body.String(), "invalid_cursor")) {
			t.Errorf("sort %s with a price:asc cursor: %d %s, want %v", sort, rec.Code, rec.Body.String(), map[bool]string{true: "200", false: "400 invalid_cursor"}[wantOK])
		}
	}
}

func TestBrowse_TooManyValues(t *testing.T) {
	t.Parallel()
	a, _, _ := browseApp(t)
	var q []string
	for i := range 26 {
		q = append(q, "state=S"+string(rune('A'+i)))
	}
	rec := doRequest(t, wireMux(t, tenantClaims(browseClaims()), a), "GET", "/api/v1/marketplace/leads?"+strings.Join(q, "&"), nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), listquery.CodeTooManyValues) {
		t.Fatalf("26 states: %d %s, want 400 too_many_values", rec.Code, rec.Body.String())
	}
}

// What the filters turn into, one row per filter: the multi-value ones are repeated params, the flags are on only when true.
func TestBrowse_FiltersMultiValue(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		query string
		check func(query.MarketplaceFilter) bool
	}{
		"states":          {"state=MH&state=GJ", func(f query.MarketplaceFilter) bool { return strings.Join(f.States, ",") == "MH,GJ" }},
		"districts":       {"district=Pune&district=Thane", func(f query.MarketplaceFilter) bool { return len(f.Districts) == 2 }},
		"cities":          {"city=Pune", func(f query.MarketplaceFilter) bool { return len(f.Cities) == 1 }},
		"pincode prefix":  {"pincode_prefix=411&pincode_prefix=400", func(f query.MarketplaceFilter) bool { return len(f.PincodePrefixes) == 2 }},
		"business types":  {"business_type=PCD&business_type=ThirdParty", func(f query.MarketplaceFilter) bool { return len(f.BusinessTypes) == 2 }},
		"medicine system": {"medicine_system=Allopathic", func(f query.MarketplaceFilter) bool { return len(f.MedicineSystems) == 1 }},
		"order values":    {"order_value=Upto25000&order_value=Above50000", func(f query.MarketplaceFilter) bool { return len(f.OrderValues) == 2 }},
		"buy timelines":   {"buy_timeline=WithinWeek", func(f query.MarketplaceFilter) bool { return len(f.BuyTimelines) == 1 }},
		"tiers":           {"tier=standard&tier=premium", func(f query.MarketplaceFilter) bool { return len(f.Tiers) == 2 }},
		"product ranges":  {"product_ranges=Antibiotics&product_ranges=Cardiac", func(f query.MarketplaceFilter) bool { return len(f.ProductRanges) == 2 }},
		"dosage forms":    {"dosage_forms=Tablet", func(f query.MarketplaceFilter) bool { return len(f.DosageForms) == 1 }},
		"flags": {"has_drug_licence=true&has_gst=true&gst_verified=false&exclusive=true", func(f query.MarketplaceFilter) bool {
			return f.HasDrugLicence != nil && f.HasGst != nil && f.GstVerified == nil && f.Exclusive != nil
		}},
		"price range": {"price_min=1000&price_max=50000", func(f query.MarketplaceFilter) bool {
			return f.PriceMinPaisa != nil && *f.PriceMinPaisa == 1000 && f.PriceMaxPaisa != nil && *f.PriceMaxPaisa == 50000
		}},
		"verified within days": {"verified_within_days=30", func(f query.MarketplaceFilter) bool {
			return f.VerifiedWithinDays != nil && *f.VerifiedWithinDays == 30
		}},
		"slots min": {"slots_min=3", func(f query.MarketplaceFilter) bool { return f.SlotsMin != nil && *f.SlotsMin == 3 }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, m, _ := browseApp(t)
			rec := doRequest(t, wireMux(t, tenantClaims(browseClaims()), a), "GET", "/api/v1/marketplace/leads?"+tc.query, nil)
			if rec.Code != http.StatusOK || !tc.check(m.LastCall.Filter) {
				t.Fatalf("%s: %d %s, filter %+v", tc.query, rec.Code, rec.Body.String(), m.LastCall.Filter)
			}
		})
	}
}

// A filter never confirms more of a pincode than the card shows, and a value that is not one is refused.
func TestBrowse_RefusesWhatItCannotFilterBy(t *testing.T) {
	t.Parallel()
	a, _, _ := browseApp(t)
	mux := wireMux(t, tenantClaims(browseClaims()), a)
	for _, q := range []string{
		"pincode_prefix=4110", "pincode_prefix=411001", "pincode_prefix=41", "pincode_prefix=4a1", // longer or shorter than the masked pincode shows
		"business_type=Wholesale", "tier=diamond", "verified_within_days=14", "slots_min=0", "slots_min=2&slots_min=3", "price_max=-1",
		"has_gst=maybe", "q=a",
	} {
		rec := doRequest(t, mux, "GET", "/api/v1/marketplace/leads?"+q, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", q, rec.Code, rec.Body.String())
		}
	}
}

// The search is words made of letters and digits, each matched against the card's own tokens; a LIKE wildcard never gets in.
func TestBrowse_SearchMatchesTokenPrefix(t *testing.T) {
	t.Parallel()
	a, m, _ := browseApp(t)
	rec := doRequest(t, wireMux(t, tenantClaims(browseClaims()), a), "GET", "/api/v1/marketplace/leads?q="+url.QueryEscape("  PU% _ne  anti-bio "), nil)
	if rec.Code != http.StatusOK || strings.Join(m.LastCall.Filter.Q, ",") != "pu,ne,anti,bio" {
		t.Fatalf("search tokens = %v (%d %s), want pu, ne, anti, bio (a hyphen separates words, as in the lead's own tokens)", m.LastCall.Filter.Q, rec.Code, rec.Body.String())
	}
}

// A company on a free allowance is quoted nothing to pay and the list price beside it; a blocked account (here the allowance
// is spent) is told why once on the page and the quote stays what it would cost.
func TestBrowse_QuoteStaysFreeWhenBlocked(t *testing.T) {
	t.Parallel()
	a, m, accounts := browseApp(t)
	claims := tenantClaims(browseClaims())
	one := 1
	tenantID := leadaccount.TenantID(claims.TenantID)
	leadaccounttest.SeedComplimentary(t, accounts, tenantID, &one, browseNow)
	m.Leads = []query.MarketplaceLead{sampleLead("01a285f2-17a8-7b55-a0a4-415d907a57fc")}
	if err := accounts.UpdateByID(t.Context(), tenantID, func(l *leadaccount.LeadAccount) (bool, error) {
		_, err := l.Answer("01a285f2-17a8-7b55-a0a4-415d907a5701", 100, browseNow)
		return err == nil, err
	}); err != nil {
		t.Fatalf("spend the allowance: %v", err)
	}
	rec := doRequest(t, wireMux(t, claims, a), "GET", "/api/v1/marketplace/leads", nil)
	var out ports.BrowseMarketplaceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Items) != 1 {
		t.Fatalf("browse: %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	q := out.Items[0].Quote
	if out.AccountBlock == nil || *out.AccountBlock != leadaccount.CodeAllowanceExhausted || q.PricingMode != "complimentary" || q.AmountPaisa != 0 || q.ListPricePaisa != 45000 {
		t.Errorf("account block %v quote %+v, want allowance_exhausted and a free quote beside the list price 45000", out.AccountBlock, q)
	}
}

func TestBrowse_QuoteFreeDuringPilot(t *testing.T) {
	t.Parallel()
	a, m, accounts := browseApp(t)
	claims := tenantClaims(browseClaims())
	five := 5
	leadaccounttest.SeedComplimentary(t, accounts, leadaccount.TenantID(claims.TenantID), &five, browseNow)
	m.Leads = []query.MarketplaceLead{sampleLead("01a285f2-17a8-7b55-a0a4-415d907a57fc")}
	rec := doRequest(t, wireMux(t, claims, a), "GET", "/api/v1/marketplace/leads", nil)
	var out ports.BrowseMarketplaceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Items) != 1 || out.AccountBlock != nil {
		t.Fatalf("browse: %d %s (%v), want one lead and no block", rec.Code, rec.Body.String(), err)
	}
	it := out.Items[0]
	if it.Quote.PricingMode != "complimentary" || it.Quote.AmountPaisa != 0 || it.Quote.ListPricePaisa != 45000 || it.SlotsLeft != 4 || it.Buyers != 2 || it.Exclusive {
		t.Errorf("lead = %+v, want a free quote at list 45000, 4 slots left, 2 buyers, not exclusive", it)
	}
	if it.MaskedName != "R*** S***" || it.PincodeMasked != "411***" {
		t.Errorf("identity = %q %q, want it masked", it.MaskedName, it.PincodeMasked)
	}
}

func TestBrowse_NeedsBrowsePermission(t *testing.T) {
	t.Parallel()
	a, _, _ := browseApp(t)
	for _, path := range []string{"/api/v1/marketplace/leads", "/api/v1/marketplace/leads/01a285f2-17a8-7b55-a0a4-415d907a57fc"} {
		rec := doRequest(t, wireMux(t, tenantClaims([]string{permission.IdentityPermissions.Marketplace.Wallet.Read}), a), "GET", path, nil)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s without browse: %d, want 403", path, rec.Code)
		}
	}
}

func TestLeadDetail_SoldOutNotOwnedIs404(t *testing.T) {
	t.Parallel()
	a, _, _ := browseApp(t)
	rec := doRequest(t, wireMux(t, tenantClaims(browseClaims()), a), "GET", "/api/v1/marketplace/leads/01a285f2-17a8-7b55-a0a4-415d907a57fc", nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), ports.ErrCodeLeadNotFound) {
		t.Fatalf("a lead the company may not see: %d %s, want 404 lead_not_found", rec.Code, rec.Body.String())
	}
}

func TestLeadDetail_ShowsTheBreakdownAndTheHistoryWithoutNotes(t *testing.T) {
	t.Parallel()
	a, m, accounts := browseApp(t)
	claims := tenantClaims(browseClaims())
	five := 5
	leadaccounttest.SeedComplimentary(t, accounts, leadaccount.TenantID(claims.TenantID), &five, browseNow)
	id := "01a285f2-17a8-7b55-a0a4-415d907a57fc"
	m.Details[platformlead.ID(id)] = query.MarketplaceLeadDetail{
		Lead: sampleLead(id), PublicNote: "Runs two shops", ConsentRecorded: true, BasePaisa: 50000,
		Calls: []query.VerificationCall{{At: browseNow.Add(-48 * time.Hour), Outcome: "busy"}, {At: browseNow.Add(-24 * time.Hour), Outcome: "verified"}},
	}
	rec := doRequest(t, wireMux(t, claims, a), "GET", "/api/v1/marketplace/leads/"+id, nil)
	var out ports.MarketplaceLeadDetailDto
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("detail: %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	b := out.QuoteBreakdown
	if b.BasePaisa != 50000 || b.VolumeDiscountBps != 1000 || b.ListPricePaisa != 45000 || b.PricingMode != "complimentary" || b.AmountPaisa != 0 {
		t.Errorf("breakdown = %+v, want base 50000, 1000 bps off, list 45000, free", b)
	}
	if !out.ConsentRecorded || out.PublicNote != "Runs two shops" || len(out.VerificationCalls) != 2 || out.VerificationCalls[1].Outcome != "verified" || out.Owned || out.Purchase != nil {
		t.Errorf("detail = %+v, want the note, consent, two calls, not owned", out)
	}
	for _, banned := range []string{`"notes"`, `"logged_by`, `"email"`, `"mobile`, `"gst_number"`, `"pan_number"`, `"street"`} {
		if strings.Contains(rec.Body.String(), banned) {
			t.Errorf("the detail carries %s: %s", banned, rec.Body.String())
		}
	}
}

// The cursor the browse issues for the order-value sort carries the rank and the time, and the next page asks after both.
func TestBrowse_OrderValueCursorCarriesRankAndTime(t *testing.T) {
	t.Parallel()
	a, m, _ := browseApp(t)
	m.Leads = []query.MarketplaceLead{sampleLead("01a285f2-17a8-7b55-a0a4-415d907a57fc"), sampleLead("01a285f2-17a8-7b56-a0a4-415d907a57fc")}
	claims := tenantClaims(browseClaims())
	mux := wireMux(t, claims, a)
	rec := doRequest(t, mux, "GET", "/api/v1/marketplace/leads?sort=order_value:desc&page_size=1", nil)
	var out ports.BrowseMarketplaceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.NextCursor == "" {
		t.Fatalf("page: %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	c, err := pagination.DecodeBound(out.NextCursor, query.MarketplaceLeadsCursorBind(platformlead.TenantID(claims.TenantID)), "order_value:desc", pagination.ValueTimeNum)
	if err != nil || c.Num == nil || *c.Num != 2 || !c.SortValue.Equal(browseNow.Add(-time.Hour)) {
		t.Fatalf("cursor = %+v (%v), want rank 2 and the lead's verification time", c, err)
	}
}

var sealOnce sync.Once

// sealPlatformSpecs seals the platform's list specs as the server does at startup (cmd/internal/listregistry), so the handlers
// parse through their registered instances.
func sealPlatformSpecs(t *testing.T) {
	t.Helper()
	sealOnce.Do(func() {
		for _, s := range ports.ListSpecs() {
			if err := listquery.Seal(s); err != nil {
				t.Fatalf("seal %s: %v", s.Key, err)
			}
		}
	})
}

// onePurchase answers one fixed purchase record.
type onePurchase struct{ rec query.PurchaseRecord }

func (o onePurchase) GetPurchase(context.Context, platformlead.TenantID, platformlead.PurchaseID) (query.PurchaseRecord, error) {
	return o.rec, nil
}

// A lead the company bought answers owned with the purchase as the caller may read it: a reader of all the company's
// purchases gets it; a buyer without that permission gets it for their own purchase and only owned (no purchase) for another
// member's.
func TestLeadDetail_OwnedAnswersPurchase(t *testing.T) {
	t.Parallel()
	const purchaseID = "01a285f2-17a8-7b55-a0a4-415d907a57f9"
	id := "01a285f2-17a8-7b55-a0a4-415d907a57fc"
	rec := record(purchaseID, "confirmed", browseNow.Add(-time.Hour))
	rec.Purchase.LeadID = platformlead.ID(id)
	rec.Lead = &query.LeadFacts{MaskedName: "R*** S***", City: "Pune", District: "Pune", State: "Maharashtra", Tier: "standard"}

	detail := func(t *testing.T, perms []string, own bool) (ports.MarketplaceLeadDetailDto, string) {
		t.Helper()
		a, m, _ := browseApp(t)
		claims := tenantClaims(append(browseClaims(), perms...))
		r := rec
		r.Purchase.MembershipID = unverifiedcontact.MembershipID(ids.NewV7().String())
		if own {
			r.Purchase.MembershipID = unverifiedcontact.MembershipID(claims.MembershipID)
		}
		a.Queries.GetPurchase = query.NewGetPurchaseHandler(onePurchase{rec: r}, func() time.Time { return browseNow })
		m.Details[platformlead.ID(id)] = query.MarketplaceLeadDetail{Lead: sampleLead(id), BasePaisa: 50000, PurchaseID: purchaseID}
		w := doRequest(t, wireMux(t, claims, a), "GET", "/api/v1/marketplace/leads/"+id, nil)
		var out ports.MarketplaceLeadDetailDto
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
			t.Fatalf("detail: %d %s (%v)", w.Code, w.Body.String(), err)
		}
		return out, w.Body.String()
	}

	t.Run("a reader of the company's purchases", func(t *testing.T) {
		t.Parallel()
		out, body := detail(t, purchaseClaims(), false)
		if !out.Owned || out.Purchase == nil || out.Purchase.ID != purchaseID || out.Purchase.State != "confirmed" || out.Purchase.Lead == nil || out.Purchase.Lead.MaskedName != "R*** S***" {
			t.Errorf("detail = %+v, want owned with the confirmed purchase and its masked lead: %s", out, body)
		}
	})
	t.Run("the buyer of it", func(t *testing.T) {
		t.Parallel()
		out, _ := detail(t, []string{permission.IdentityPermissions.Marketplace.Leads.Purchase}, true)
		if !out.Owned || out.Purchase == nil || out.Purchase.ID != purchaseID {
			t.Errorf("detail = %+v, want owned with their own purchase", out)
		}
	})
	t.Run("another member's purchase is owned but not theirs to read", func(t *testing.T) {
		t.Parallel()
		out, body := detail(t, []string{permission.IdentityPermissions.Marketplace.Leads.Purchase}, false)
		if !out.Owned || out.Purchase != nil {
			t.Errorf("detail = %+v, want owned with no purchase: %s", out, body)
		}
	})
}

// A browse cursor opens only for the company and the list that issued it (a cursor is never replayable across scope): the real
// next_cursor of one company's page is 400 invalid_cursor for another company and for a cursor another list issued.
func TestBrowse_CursorIsBoundToItsCompanyAndList(t *testing.T) {
	t.Parallel()
	a, m, _ := browseApp(t)
	m.Leads = []query.MarketplaceLead{sampleLead("01a285f2-17a8-7b55-a0a4-415d907a57fc"), sampleLead("01a285f2-17a8-7b56-a0a4-415d907a57fc")}
	mine, other := tenantClaims(browseClaims()), tenantClaims(browseClaims())
	rec := doRequest(t, wireMux(t, mine, a), "GET", "/api/v1/marketplace/leads?page_size=1", nil)
	var out ports.BrowseMarketplaceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.NextCursor == "" {
		t.Fatalf("page: %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	path := "/api/v1/marketplace/leads?page_size=1&cursor="
	if rec := doRequest(t, wireMux(t, mine, a), "GET", path+out.NextCursor, nil); rec.Code != http.StatusOK {
		t.Errorf("its own cursor: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, wireMux(t, other, a), "GET", path+out.NextCursor, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_cursor") {
		t.Errorf("another company's cursor: %d %s, want 400 invalid_cursor", rec.Code, rec.Body.String())
	}
	foreign, err := pagination.Encode(pagination.Cursor{Key: "last_verified_at:desc", SortValue: browseNow, ID: "01a285f2-17a8-7b55-a0a4-415d907a57fc", Bind: query.PurchasesCursorBind(platformlead.TenantID(mine.TenantID), nil)})
	if err != nil {
		t.Fatal(err)
	}
	if rec := doRequest(t, wireMux(t, mine, a), "GET", path+foreign, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_cursor") {
		t.Errorf("another list's cursor: %d %s, want 400 invalid_cursor", rec.Code, rec.Body.String())
	}
}
