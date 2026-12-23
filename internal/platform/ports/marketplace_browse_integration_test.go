//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP bounds the container start; each request uses t.Context().
// arch-test:no-synctest — a real wired API over a real Postgres; nothing here waits on a clock.
package ports_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

// A company that has not bought a lead never reads who it is: not in the list, not in the detail, not through a search or
// a filter (finding I7: the browse once sent the full name and the pincode of leads nobody had bought).
func TestHTTP_Marketplace_BrowseNeverShowsWhoAnUnboughtLeadIs(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	const (
		name, mobile, gst, street, email, pincode = "Zorander Kwiatkowski Traders", "+919812345678", "27ZZZZZ9999Z1Z5", "77 Quiet Lane Behind The Mill", "zorander@private.test", "411057"
	)
	leadID := f.VerifiedLeadOf(t, op, platformports.CreateUnverifiedContactRequest{
		ContactName: name, MobileE164: mobile, Email: email, Pincode: pincode, City: "Pune", District: "Pune", State: "Maharashtra", Street: street,
		HasGst: true, GstNumber: gst, HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic",
		ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	})
	b := f.Id.RegisterAndLogin(t, "browser-co")
	b.AccessToken = f.MintBuyerToken(t, b)

	raw := []string{"Zorander", "Kwiatkowski", "9812345678", gst, "27ZZZZZ", street, "Quiet Lane", email, "private.test", pincode, "057"}
	get := func(path string) hosttest.HttpResp {
		t.Helper()
		return f.Id.AuthedJSON(t, http.MethodGet, path, b.AccessToken, nil)
	}
	// ids and timestamps are random digits that can hold the pincode's hidden "057" by chance, so they are left out
	chance := regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\d{4}-\d\d-\d\dT[0-9:.]+(Z|[+-]\d\d:\d\d)`)
	clean := func(what string, r hosttest.HttpResp) {
		t.Helper()
		body := strings.ToLower(chance.ReplaceAllString(string(r.Body), ""))
		for _, v := range raw {
			if strings.Contains(body, strings.ToLower(v)) {
				t.Errorf("%s answers %q: %s", what, v, r.Body)
			}
		}
	}

	list := get("/api/v1/marketplace/leads")
	var page platformports.BrowseMarketplaceResponse
	if list.Status != http.StatusOK || json.Unmarshal(list.Body, &page) != nil || len(page.Items) != 1 || page.Items[0].ID != leadID {
		t.Fatalf("browse: %d %s, want the one lead", list.Status, list.Body)
	}
	if it := page.Items[0]; it.MaskedName != "Z*** K*** Traders" || it.PincodeMasked != "411***" || it.City != "Pune" {
		t.Errorf("card %+v, want the masked name and pincode and the city", it)
	}
	clean("the list", list)

	detail := get("/api/v1/marketplace/leads/" + leadID)
	if detail.Status != http.StatusOK {
		t.Fatalf("detail: %d %s", detail.Status, detail.Body)
	}
	clean("the detail", detail)

	// Every way in: a search by each raw value, the full pincode, the prefix, other filters. None may confirm the lead.
	for _, q := range []string{"zorander", "kwiatkowski", "9812345678", "27zzzzz9999z1z5", "411057", "quiet", "private"} {
		r := get("/api/v1/marketplace/leads?q=" + url.QueryEscape(q))
		clean("the search "+q, r)
		var p platformports.BrowseMarketplaceResponse
		if r.Status == http.StatusOK && json.Unmarshal(r.Body, &p) == nil && len(p.Items) != 0 {
			t.Errorf("the search %q finds the lead: %s", q, r.Body)
		}
	}
	for _, path := range []string{
		"/api/v1/marketplace/leads?pincode=411057", "/api/v1/marketplace/leads?pincode_prefix=411",
		"/api/v1/marketplace/leads?has_gst=true&state=Maharashtra", "/api/v1/marketplace/leads?sort=price:asc",
	} {
		clean(path, get(path))
	}
	if r := get("/api/v1/marketplace/leads?pincode_prefix=411057"); r.Status != http.StatusBadRequest {
		t.Errorf("a full pincode as the prefix = %d, want 400", r.Status)
	}
	if r := get("/api/v1/marketplace/leads?pincode_prefix=411"); r.Status != http.StatusOK || !strings.Contains(string(r.Body), leadID) {
		t.Errorf("the prefix of what the card shows = %d %s, want the lead", r.Status, r.Body)
	}
}

// Every offered sort walks the leads in pages, each once; a cursor of another sort and a sort that is not offered are 400.
func TestHTTP_Marketplace_BrowseSortsAndPages(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	want := map[string]bool{}
	for i := range 5 {
		want[f.VerifiedLead(t, op, fmt.Sprintf("Ordinary Pharma %d", i))] = true
	}
	b := f.Id.RegisterAndLogin(t, "pager-co")
	b.AccessToken = f.MintBuyerToken(t, b)

	for _, sort := range []string{"", "last_verified_at:desc", "price:asc", "price:desc", "slots:desc", "order_value:desc"} {
		t.Run("sort="+sort, func(t *testing.T) {
			t.Parallel()
			seen := map[string]bool{}
			cursor := ""
			for range 4 {
				path := "/api/v1/marketplace/leads?page_size=2"
				if sort != "" {
					path += "&sort=" + url.QueryEscape(sort)
				}
				if cursor != "" {
					path += "&cursor=" + url.QueryEscape(cursor)
				}
				r := f.Id.AuthedJSON(t, http.MethodGet, path, b.AccessToken, nil)
				var p platformports.BrowseMarketplaceResponse
				if r.Status != http.StatusOK || json.Unmarshal(r.Body, &p) != nil {
					t.Fatalf("%s: %d %s", path, r.Status, r.Body)
				}
				for _, it := range p.Items {
					if seen[it.ID] {
						t.Fatalf("%s twice", it.ID)
					}
					seen[it.ID] = true
				}
				if !p.HasMore {
					break
				}
				cursor = p.NextCursor
			}
			if len(seen) != len(want) {
				t.Fatalf("walked %d of %d", len(seen), len(want))
			}
		})
	}

	r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads?page_size=1&sort=price:asc", b.AccessToken, nil)
	var p platformports.BrowseMarketplaceResponse
	if err := json.Unmarshal(r.Body, &p); err != nil || p.NextCursor == "" {
		t.Fatalf("first page %s", r.Body)
	}
	for _, path := range []string{
		"/api/v1/marketplace/leads?sort=slots:desc&cursor=" + url.QueryEscape(p.NextCursor),
		"/api/v1/marketplace/leads?sort=name:asc",
		"/api/v1/marketplace/leads?exclusive=maybe",
		"/api/v1/marketplace/leads?q=a",
	} {
		if r := f.Id.AuthedJSON(t, http.MethodGet, path, b.AccessToken, nil); r.Status != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", path, r.Status, r.Body)
		}
	}
}

// My purchases shows what was paid beside the list price, and the allowance statement the same use with the lead masked; a
// declined request is not a line and its kind is not offered.
func TestHTTP_Marketplace_MyPurchasesShowsFreeWithListPrice(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	lead := f.VerifiedLeadOf(t, op, platformports.CreateUnverifiedContactRequest{
		ContactName: "Mehta Medical Agency", MobileE164: "+919800011122", Email: "mehta@private.test", Pincode: "380001", City: "Ahmedabad", District: "Ahmedabad",
		State: "Gujarat", HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic", ProductRanges: []string{"Antibiotics"},
		DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	})
	b := f.BuyerWithAllowance(t, "mypurchases", 3)
	b.AccessToken = f.MintBuyerTokenWith(t, b, permission.IdentityPermissions.Marketplace.Leads.Browse, permission.IdentityPermissions.Marketplace.Leads.Purchase,
		permission.IdentityPermissions.Marketplace.Wallet.Read, permission.IdentityPermissions.Marketplace.Purchases.Read)
	id := hosttest.CreatedID(t, f.RequestPurchase(t, b, lead))
	f.WaitPurchase(t, b, id, "confirmed")

	r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/purchases?state=confirmed&pricing_mode=complimentary", b.AccessToken, nil)
	var page platformports.ListPurchasesResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil || len(page.Items) != 1 {
		t.Fatalf("my purchases: %d %s", r.Status, r.Body)
	}
	it := page.Items[0]
	if it.ID != id || it.AmountPaisa == nil || *it.AmountPaisa != 0 || it.ListPricePaisa <= 0 || it.Lead == nil || it.Lead.MaskedName != "M*** Medical Agency" || it.Lead.City != "Ahmedabad" {
		t.Errorf("purchase = %+v, want 0 paid beside a list price, the masked lead and its city", it)
	}
	if strings.Contains(string(r.Body), "Mehta") || strings.Contains(string(r.Body), "9800011122") {
		t.Errorf("my purchases carries the raw identity: %s", r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/purchases?state=failed", b.AccessToken, nil); !strings.Contains(string(r.Body), `"items":[]`) {
		t.Errorf("failed filter: %d %s, want no items", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/purchases?q=ahmed", b.AccessToken, nil); !strings.Contains(string(r.Body), id) {
		t.Errorf("search by the lead's city: %d %s, want the purchase", r.Status, r.Body)
	}

	e := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet/entries", b.AccessToken, nil)
	var entries platformports.ListWalletEntriesResponse
	if e.Status != http.StatusOK || json.Unmarshal(e.Body, &entries) != nil || len(entries.Items) != 1 {
		t.Fatalf("statement: %d %s", e.Status, e.Body)
	}
	line := entries.Items[0]
	if line.Kind != "complimentary_use" || line.PurchaseID != id || line.AmountPaisa != 0 || line.ListPricePaisa != it.ListPricePaisa || line.AllowanceUsedAfter != 1 ||
		line.Lead == nil || line.Lead.MaskedName != "M*** Medical Agency" || line.Lead.City != "Ahmedabad" || line.LeadID == nil || *line.LeadID != lead {
		t.Errorf("line = %+v", line)
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet/entries?kind=declined", b.AccessToken, nil); r.Status != http.StatusBadRequest {
		t.Errorf("kind=declined = %d %s, want 400", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/lead-wallet/entries?kind=charge", b.AccessToken, nil); !strings.Contains(string(r.Body), `"items":[]`) {
		t.Errorf("charge kind of a free account: %d %s, want no lines", r.Status, r.Body)
	}
}

// An operator reads a company's allowance statement and purchases inside its scope only as a super user; another operator,
// holding the same permissions, is refused.
func TestHTTP_Wallet_ReadUnderOperatorScopeIsSuperOnly(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	company := f.Id.RegisterAndLogin(t, "walletscope")
	perms := []string{permission.IdentityPermissions.Marketplace.Wallet.Read, permission.IdentityPermissions.Marketplace.Purchases.Read}
	super := f.Id.MintPlatformTokenWith(t, perms, true)
	ordinary := f.Id.MintPlatformTokenWith(t, perms, false)
	for _, path := range []string{"/api/v1/lead-wallet", "/api/v1/lead-wallet/entries", "/api/v1/marketplace/purchases"} {
		if r := f.Id.DoWithHeaders(t, http.MethodGet, path, super, nil, hosttest.ScopeHdr(company.TenantID)); r.Status != http.StatusOK {
			t.Errorf("super operator in scope, GET %s = %d %s, want 200", path, r.Status, r.Body)
		}
		if r := f.Id.DoWithHeaders(t, http.MethodGet, path, ordinary, nil, hosttest.ScopeHdr(company.TenantID)); r.Status != http.StatusForbidden {
			t.Errorf("ordinary operator in scope, GET %s = %d %s, want 403", path, r.Status, r.Body)
		}
	}
}
