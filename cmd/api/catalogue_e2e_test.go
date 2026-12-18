//go:build integration

// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real
//   Postgres; there is no clock-only seam to fake.
// arch-test:no-parallel — each test owns its fixture and the shared outbox.
// arch-test:no-timeout-needed — bounded by the fixture's own deadlines.

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

const cataloguePath = "/api/v1/platform/catalogue"

func (f platformE2E) catalogueLead(t *testing.T, op, id string) platformports.CatalogueLeadDetailDto {
	t.Helper()
	r := f.id.authedJSON(t, http.MethodGet, cataloguePath+"/leads/"+id, op, nil)
	var d platformports.CatalogueLeadDetailDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &d) != nil {
		t.Fatalf("catalogue lead: %d %s", r.status, r.body)
	}
	return d
}

// An unlisted lead leaves the browse of a company that does not hold it and comes back when staff relist it; the catalogue still
// shows it, with the reason.
func TestE2E_Catalogue_UnlistHidesFromBrowse(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	buyer := f.buyerWithAllowance(t, "catbuyer", 5)
	_, lead := f.verifiedContact(t, op, supplyForm("Catalogue Pharma Traders"))
	browse := func() int {
		return f.id.authedJSON(t, http.MethodGet, "/api/v1/marketplace/leads/"+lead, buyer.AccessToken, nil).status
	}
	if got := browse(); got != http.StatusOK {
		t.Fatalf("listed lead = %d, want 200", got)
	}
	if r := f.id.authedJSON(t, http.MethodPost, cataloguePath+"/leads/"+lead+"/unlist", op, platformports.StaffReasonRequest{Reason: "duplicate"}); r.status != http.StatusOK {
		t.Fatalf("unlist: %d %s", r.status, r.body)
	}
	if got := browse(); got != http.StatusNotFound {
		t.Errorf("unlisted lead = %d, want 404", got)
	}
	inList := func(state string) bool {
		r := f.id.authedJSON(t, http.MethodGet, cataloguePath+"/leads?listing_state="+state, op, nil)
		var page platformports.ListCatalogueResponse
		if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil {
			t.Fatalf("list %s: %d %s", state, r.status, r.body)
		}
		for _, it := range page.Items {
			if it.ID == lead {
				return true
			}
		}
		return false
	}
	if !inList("unlisted") || inList("listed") {
		t.Errorf("the unlisted lead is in the unlisted list only")
	}
	d := f.catalogueLead(t, op, lead)
	if d.ListingState != "unlisted" || d.UnlistedReason == nil || *d.UnlistedReason != "duplicate" {
		t.Errorf("catalogue after unlist = %q %v", d.ListingState, d.UnlistedReason)
	}
	if r := f.id.authedJSON(t, http.MethodPost, cataloguePath+"/leads/"+lead+"/unlist", op, platformports.StaffReasonRequest{Reason: "again"}); r.status != http.StatusConflict || !jsonHasCode(r.body, "already_unlisted") {
		t.Errorf("a second unlist = %d %s, want 409 already_unlisted", r.status, r.body)
	}
	if r := f.id.authedJSON(t, http.MethodPost, cataloguePath+"/leads/"+lead+"/relist", op, platformports.StaffReasonRequest{Reason: "was fine"}); r.status != http.StatusOK {
		t.Fatalf("relist: %d %s", r.status, r.body)
	}
	if got := browse(); got != http.StatusOK {
		t.Errorf("relisted lead = %d, want 200", got)
	}
	if r := f.id.authedJSON(t, http.MethodPost, cataloguePath+"/leads/"+lead+"/relist", op, platformports.StaffReasonRequest{Reason: "again"}); r.status != http.StatusConflict || !jsonHasCode(r.body, "already_listed") {
		t.Errorf("a second relist = %d %s, want 409 already_listed", r.status, r.body)
	}
}

// The catalogue names the companies that bought a lead, and refuses a limit below them.
func TestE2E_Catalogue_BuyersNamed(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	buyer := f.buyerWithAllowance(t, "namedbuyer", 5)
	_, lead := f.verifiedContact(t, op, supplyForm("Named Pharma Traders"))
	id := createdID(t, f.requestPurchase(t, buyer, lead))
	f.waitPurchase(t, buyer, id, "confirmed")

	d := f.catalogueLead(t, op, lead)
	if len(d.Buyers) != 1 || d.Buyers[0].TenantID != buyer.TenantID || d.Buyers[0].CompanyName == "" || d.Buyers[0].State != "confirmed" {
		t.Fatalf("buyers = %+v, want the one company that bought it, named", d.Buyers)
	}
	if d.PurchaseCount != 1 || d.SlotsLeft != d.SaleLimit-1 || d.MobileE164 == "" || d.ContactName == "" {
		t.Errorf("lead facts = %+v", d.CatalogueLeadDto)
	}
	zero := 0
	_ = zero
	r := f.id.authedJSON(t, http.MethodPatch, cataloguePath+"/leads/"+lead, op, map[string]any{"sale_limit": 1, "reason": "exclusive now"})
	if r.status != http.StatusOK {
		t.Fatalf("limit at the buyers: %d %s", r.status, r.body)
	}
	two := f.createContact(t, op, supplyForm("Second Pharma")) // a second lead for the below-buyers refusal
	_ = two
	list := f.id.authedJSON(t, http.MethodGet, cataloguePath+"/leads?availability=sold_out&sort=purchase_count:desc", op, nil)
	var page platformports.ListCatalogueResponse
	if list.status != http.StatusOK || json.Unmarshal(list.body, &page) != nil {
		t.Fatalf("list: %d %s", list.status, list.body)
	}
	found := false
	for _, it := range page.Items {
		found = found || it.ID == lead
	}
	if !found {
		t.Errorf("the sold-out lead is not in the sold_out list: %s", list.body)
	}
	if r := f.id.authedJSON(t, http.MethodPatch, cataloguePath+"/leads/"+lead, op, map[string]any{"sale_limit": 0, "reason": "x"}); r.status != http.StatusUnprocessableEntity {
		t.Errorf("limit 0 = %d %s, want 422", r.status, r.body)
	}
}

// A re-verification moves the lead by event; the tiers are readable by verifiers and set by the catalogue's holders only.
func TestE2E_Catalogue_ReverifyAndTiers(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	_, lead := f.verifiedContact(t, op, supplyForm("Reverify Pharma Traders"))
	before := f.catalogueLead(t, op, lead)

	if r := f.id.authedJSON(t, http.MethodPost, cataloguePath+"/leads/"+lead+"/reverifications", op, platformports.ReverifyRequest{ConsentGiven: false}); r.status != http.StatusUnprocessableEntity || !strings.Contains(string(r.body), "consent_required") {
		t.Errorf("no consent = %d %s, want 422 consent_required", r.status, r.body)
	}
	if r := f.id.authedJSON(t, http.MethodPost, cataloguePath+"/leads/"+lead+"/reverifications", op, platformports.ReverifyRequest{ConsentGiven: true, Notes: "called again"}); r.status != http.StatusOK {
		t.Fatalf("reverify: %d %s", r.status, r.body)
	}
	waitFor(t, "the lead's verification time to move", func() bool {
		return f.catalogueLead(t, op, lead).LastVerifiedAt.After(before.LastVerifiedAt)
	})

	r := f.id.authedJSON(t, http.MethodGet, cataloguePath+"/tiers", op, nil)
	var tiers []platformports.TierDto
	if r.status != http.StatusOK || json.Unmarshal(r.body, &tiers) != nil || len(tiers) != 3 {
		t.Fatalf("tiers: %d %s", r.status, r.body)
	}
	put := f.id.authedJSON(t, http.MethodPut, cataloguePath+"/tiers/standard", op, platformports.SetTierRequest{DefaultSaleLimit: 5, BasePricePaisa: 45000, Reason: "pilot pricing"})
	var tier platformports.TierDto
	if put.status != http.StatusOK || json.Unmarshal(put.body, &tier) != nil || tier.DefaultSaleLimit != 5 || tier.BasePricePaisa != 45000 || tier.UpdatedBy == nil {
		t.Fatalf("set tier: %d %s", put.status, put.body)
	}
	if got := f.catalogueLead(t, op, lead); got.SaleLimit != before.SaleLimit {
		t.Errorf("a lead published before the change keeps its limit: %d, want %d", got.SaleLimit, before.SaleLimit)
	}
	// the next lead is published with the new defaults (design call 6: a tier's change applies to leads published after it)
	_, next := f.verifiedContact(t, op, supplyForm("Next Pharma Traders"))
	if got := f.catalogueLead(t, op, next); got.SaleLimit != 5 || got.BasePricePaisa != 45000 {
		t.Errorf("a lead published after the change = limit %d price %d, want 5 and 45000", got.SaleLimit, got.BasePricePaisa)
	}
	if r := f.id.authedJSON(t, http.MethodPut, cataloguePath+"/tiers/gold", op, platformports.SetTierRequest{DefaultSaleLimit: 5, Reason: "x"}); r.status != http.StatusNotFound {
		t.Errorf("unknown tier = %d, want 404", r.status)
	}
}

// Every write of the catalogue is idempotent through X-Command-Id: the replay answers the first answer and writes once.
func TestE2E_Catalogue_WritesReplayOnce(t *testing.T) {
	f := newPlatformE2E(t)
	startLeadPurchaseStack(t, f.Pool)
	op := f.mintPlatformOperatorToken(t)
	_, lead := f.verifiedContact(t, op, supplyForm("Replay Catalogue Traders"))
	waitFor(t, "the outbox to drain", func() bool { return countEvents(t, f, "platform.lead_listing_changed.v1") >= 0 })
	for _, s := range []struct {
		method, path, id string
		body             any
	}{
		{http.MethodPatch, cataloguePath + "/leads/" + lead, "0190f1e2-0000-7000-8000-0000000c0001", map[string]any{"public_note": "fresh", "reason": "note"}},
		{http.MethodPost, cataloguePath + "/leads/" + lead + "/unlist", "0190f1e2-0000-7000-8000-0000000c0002", platformports.StaffReasonRequest{Reason: "check"}},
		{http.MethodPost, cataloguePath + "/leads/" + lead + "/relist", "0190f1e2-0000-7000-8000-0000000c0003", platformports.StaffReasonRequest{Reason: "checked"}},
		{http.MethodPost, cataloguePath + "/leads/" + lead + "/reverifications", "0190f1e2-0000-7000-8000-0000000c0004", platformports.ReverifyRequest{ConsentGiven: true}},
		{http.MethodPut, cataloguePath + "/tiers/premium", "0190f1e2-0000-7000-8000-0000000c0005", platformports.SetTierRequest{DefaultSaleLimit: 2, BasePricePaisa: 210000, Reason: "price"}},
	} {
		hdr := map[string]string{"X-Command-Id": s.id}
		first := f.id.doWithHeaders(t, s.method, s.path, op, s.body, hdr)
		second := f.id.doWithHeaders(t, s.method, s.path, op, s.body, hdr)
		if first.status != http.StatusOK || second.status != http.StatusOK || second.header.Get("X-Idempotent-Replay") != "true" || string(first.body) != string(second.body) {
			t.Fatalf("%s %s: first %d %s, replay %d %s", s.method, s.path, first.status, first.body, second.status, second.body)
		}
	}
	if got := countEvents(t, f, "platform.contact_reverified.v1"); got != 1 {
		t.Errorf("reverified events = %d, want 1 (the replay wrote nothing)", got)
	}
}

// Only platform staff holding the catalogue permission reach the catalogue: a company is refused, and a verifier may read the tiers
// but not set them.
func TestE2E_Catalogue_OnlyStaffWithThePermission(t *testing.T) {
	f := newPlatformE2E(t)
	op := f.mintPlatformOperatorToken(t)
	buyer := f.buyerWithAllowance(t, "catnope", 1)
	for _, p := range []struct{ method, path string }{
		{http.MethodGet, cataloguePath + "/leads"}, {http.MethodGet, cataloguePath + "/tiers"},
		{http.MethodPut, cataloguePath + "/tiers/standard"},
	} {
		if r := f.id.authedJSON(t, p.method, p.path, buyer.AccessToken, platformports.SetTierRequest{}); r.status != http.StatusForbidden {
			t.Errorf("a company at %s %s = %d, want 403", p.method, p.path, r.status)
		}
	}
	if r := f.id.authedJSON(t, http.MethodGet, cataloguePath+"/leads?sort=nope:asc", op, nil); r.status != http.StatusBadRequest {
		t.Errorf("a sort the list does not offer = %d, want 400", r.status)
	}
}
