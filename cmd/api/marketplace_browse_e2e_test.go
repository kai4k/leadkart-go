//go:build integration

// arch-test:no-timeout-needed — startWiredPostgresForHTTP bounds the container start; each request uses t.Context().
// arch-test:no-synctest — a real wired API over a real Postgres; nothing here waits on a clock.
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

// A company that has not bought a lead never reads who it is: not in the list, not in the detail, not through a search or
// a filter (finding I7: the browse once sent the full name and the pincode of leads nobody had bought).
func TestE2E_Marketplace_BrowseNeverShowsWhoAnUnboughtLeadIs(t *testing.T) {
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	const (
		name, mobile, gst, street, email, pincode = "Zorander Kwiatkowski Traders", "+919812345678", "27ZZZZZ9999Z1Z5", "77 Quiet Lane Behind The Mill", "zorander@private.test", "411057"
	)
	leadID := f.verifiedLeadOf(t, op, platformports.CreateUnverifiedContactRequest{
		ContactName: name, MobileE164: mobile, Email: email, Pincode: pincode, City: "Pune", District: "Pune", State: "Maharashtra", Street: street,
		HasGst: true, GstNumber: gst, HasDrugLicence: true, BusinessType: "PCD", MedicineSystem: "Allopathic",
		ProductRanges: []string{"Antibiotics"}, DosageForms: []string{"Tablet"}, OrderValue: "Upto25000", BuyTimeline: "Within15Days",
	})
	b := f.id.registerAndLogin(t, "browser-co")
	b.AccessToken = f.mintBuyerToken(t, b)

	raw := []string{"Zorander", "Kwiatkowski", "9812345678", gst, "27ZZZZZ", street, "Quiet Lane", email, "private.test", pincode, "057"}
	get := func(path string) httpResp {
		t.Helper()
		return f.id.authedJSON(t, http.MethodGet, path, b.AccessToken, nil)
	}
	clean := func(what string, r httpResp) {
		t.Helper()
		for _, v := range raw {
			if strings.Contains(strings.ToLower(string(r.body)), strings.ToLower(v)) {
				t.Errorf("%s answers %q: %s", what, v, r.body)
			}
		}
	}

	list := get("/api/v1/marketplace/leads")
	var page platformports.BrowseMarketplaceResponse
	if list.status != http.StatusOK || json.Unmarshal(list.body, &page) != nil || len(page.Items) != 1 || page.Items[0].ID != leadID {
		t.Fatalf("browse: %d %s, want the one lead", list.status, list.body)
	}
	if it := page.Items[0]; it.MaskedName != "Z*** K*** Traders" || it.PincodeMasked != "411***" || it.City != "Pune" {
		t.Errorf("card %+v, want the masked name and pincode and the city", it)
	}
	clean("the list", list)

	detail := get("/api/v1/marketplace/leads/" + leadID)
	if detail.status != http.StatusOK {
		t.Fatalf("detail: %d %s", detail.status, detail.body)
	}
	clean("the detail", detail)

	// Every way in: a search by each raw value, the full pincode, the prefix, other filters. None may confirm the lead.
	for _, q := range []string{"zorander", "kwiatkowski", "9812345678", "27zzzzz9999z1z5", "411057", "quiet", "private"} {
		r := get("/api/v1/marketplace/leads?q=" + url.QueryEscape(q))
		clean("the search "+q, r)
		var p platformports.BrowseMarketplaceResponse
		if r.status == http.StatusOK && json.Unmarshal(r.body, &p) == nil && len(p.Items) != 0 {
			t.Errorf("the search %q finds the lead: %s", q, r.body)
		}
	}
	for _, path := range []string{
		"/api/v1/marketplace/leads?pincode=411057", "/api/v1/marketplace/leads?pincode_prefix=411",
		"/api/v1/marketplace/leads?has_gst=true&state=Maharashtra", "/api/v1/marketplace/leads?sort=price:asc",
	} {
		clean(path, get(path))
	}
	if r := get("/api/v1/marketplace/leads?pincode_prefix=411057"); r.status != http.StatusBadRequest {
		t.Errorf("a full pincode as the prefix = %d, want 400", r.status)
	}
	if r := get("/api/v1/marketplace/leads?pincode_prefix=411"); r.status != http.StatusOK || !strings.Contains(string(r.body), leadID) {
		t.Errorf("the prefix of what the card shows = %d %s, want the lead", r.status, r.body)
	}
}

// Every offered sort walks the leads in pages, each once; a cursor of another sort and a sort that is not offered are 400.
func TestE2E_Marketplace_BrowseSortsAndPages(t *testing.T) {
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	want := map[string]bool{}
	for i := range 5 {
		want[f.verifiedLead(t, op, fmt.Sprintf("Ordinary Pharma %d", i))] = true
	}
	b := f.id.registerAndLogin(t, "pager-co")
	b.AccessToken = f.mintBuyerToken(t, b)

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
				r := f.id.authedJSON(t, http.MethodGet, path, b.AccessToken, nil)
				var p platformports.BrowseMarketplaceResponse
				if r.status != http.StatusOK || json.Unmarshal(r.body, &p) != nil {
					t.Fatalf("%s: %d %s", path, r.status, r.body)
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

	r := f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads?page_size=1&sort=price:asc", b.AccessToken, nil)
	var p platformports.BrowseMarketplaceResponse
	if err := json.Unmarshal(r.body, &p); err != nil || p.NextCursor == "" {
		t.Fatalf("first page %s", r.body)
	}
	for _, path := range []string{
		"/api/v1/marketplace/leads?sort=slots:desc&cursor=" + url.QueryEscape(p.NextCursor),
		"/api/v1/marketplace/leads?sort=name:asc",
		"/api/v1/marketplace/leads?exclusive=maybe",
		"/api/v1/marketplace/leads?q=a",
	} {
		if r := f.id.authedJSON(t, http.MethodGet, path, b.AccessToken, nil); r.status != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", path, r.status, r.body)
		}
	}
}
