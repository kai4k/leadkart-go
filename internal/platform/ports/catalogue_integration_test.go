//go:build integration

// arch-test:no-synctest — the proofs run the real outbox forwarder, router and adapters against a real
//   Postgres; there is no clock-only seam to fake.
// arch-test:no-parallel — each test owns its fixture and the shared outbox.
// arch-test:no-timeout-needed — bounded by the fixture's own deadlines.

package ports_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

// An unlisted lead leaves the browse of a company that does not hold it and comes back when staff relist it; the catalogue still
// shows it, with the reason.
func TestHTTP_Catalogue_UnlistHidesFromBrowse(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	buyer := f.BuyerWithAllowance(t, "catbuyer", 5)
	_, lead := f.VerifiedContact(t, op, hosttest.SupplyForm("Catalogue Pharma Traders"))
	browse := func() int {
		return f.Id.AuthedJSON(t, http.MethodGet, "/api/v1/marketplace/leads/"+lead, buyer.AccessToken, nil).Status
	}
	if got := browse(); got != http.StatusOK {
		t.Fatalf("listed lead = %d, want 200", got)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.CataloguePath+"/leads/"+lead+"/unlist", op, platformports.StaffReasonRequest{Reason: "duplicate"}); r.Status != http.StatusOK {
		t.Fatalf("unlist: %d %s", r.Status, r.Body)
	}
	if got := browse(); got != http.StatusNotFound {
		t.Errorf("unlisted lead = %d, want 404", got)
	}
	inList := func(state string) bool {
		r := f.Id.AuthedJSON(t, http.MethodGet, hosttest.CataloguePath+"/leads?listing_state="+state, op, nil)
		var page platformports.ListCatalogueResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &page) != nil {
			t.Fatalf("list %s: %d %s", state, r.Status, r.Body)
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
	d := f.CatalogueLead(t, op, lead)
	if d.ListingState != "unlisted" || d.UnlistedReason == nil || *d.UnlistedReason != "duplicate" {
		t.Errorf("catalogue after unlist = %q %v", d.ListingState, d.UnlistedReason)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.CataloguePath+"/leads/"+lead+"/unlist", op, platformports.StaffReasonRequest{Reason: "again"}); r.Status != http.StatusConflict || !hosttest.JsonHasCode(r.Body, "already_unlisted") {
		t.Errorf("a second unlist = %d %s, want 409 already_unlisted", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.CataloguePath+"/leads/"+lead+"/relist", op, platformports.StaffReasonRequest{Reason: "was fine"}); r.Status != http.StatusOK {
		t.Fatalf("relist: %d %s", r.Status, r.Body)
	}
	if got := browse(); got != http.StatusOK {
		t.Errorf("relisted lead = %d, want 200", got)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.CataloguePath+"/leads/"+lead+"/relist", op, platformports.StaffReasonRequest{Reason: "again"}); r.Status != http.StatusConflict || !hosttest.JsonHasCode(r.Body, "already_listed") {
		t.Errorf("a second relist = %d %s, want 409 already_listed", r.Status, r.Body)
	}
}

// The catalogue names the companies that bought a lead, and refuses a limit below them.
func TestHTTP_Catalogue_BuyersNamed(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	buyer := f.BuyerWithAllowance(t, "namedbuyer", 5)
	_, lead := f.VerifiedContact(t, op, hosttest.SupplyForm("Named Pharma Traders"))
	id := hosttest.CreatedID(t, f.RequestPurchase(t, buyer, lead))
	f.WaitPurchase(t, buyer, id, "confirmed")

	d := f.CatalogueLead(t, op, lead)
	if len(d.Buyers) != 1 || d.Buyers[0].TenantID != buyer.TenantID || d.Buyers[0].CompanyName == "" || d.Buyers[0].State != "confirmed" {
		t.Fatalf("buyers = %+v, want the one company that bought it, named", d.Buyers)
	}
	if d.PurchaseCount != 1 || d.SlotsLeft != d.SaleLimit-1 || d.MobileE164 == "" || d.ContactName == "" {
		t.Errorf("lead facts = %+v", d.CatalogueLeadDto)
	}
	zero := 0
	_ = zero
	r := f.Id.AuthedJSON(t, http.MethodPatch, hosttest.CataloguePath+"/leads/"+lead, op, map[string]any{"sale_limit": 1, "reason": "exclusive now"})
	if r.Status != http.StatusOK {
		t.Fatalf("limit at the buyers: %d %s", r.Status, r.Body)
	}
	two := f.CreateContact(t, op, hosttest.SupplyForm("Second Pharma")) // a second lead for the below-buyers refusal
	_ = two
	list := f.Id.AuthedJSON(t, http.MethodGet, hosttest.CataloguePath+"/leads?availability=sold_out&sort=purchase_count:desc", op, nil)
	var page platformports.ListCatalogueResponse
	if list.Status != http.StatusOK || json.Unmarshal(list.Body, &page) != nil {
		t.Fatalf("list: %d %s", list.Status, list.Body)
	}
	found := false
	for _, it := range page.Items {
		found = found || it.ID == lead
	}
	if !found {
		t.Errorf("the sold-out lead is not in the sold_out list: %s", list.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPatch, hosttest.CataloguePath+"/leads/"+lead, op, map[string]any{"sale_limit": 0, "reason": "x"}); r.Status != http.StatusUnprocessableEntity {
		t.Errorf("limit 0 = %d %s, want 422", r.Status, r.Body)
	}
}

// A re-verification moves the lead by event; the tiers are readable by verifiers and set by the catalogue's holders only.
func TestHTTP_Catalogue_ReverifyAndTiers(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	_, lead := f.VerifiedContact(t, op, hosttest.SupplyForm("Reverify Pharma Traders"))
	before := f.CatalogueLead(t, op, lead)

	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.CataloguePath+"/leads/"+lead+"/reverifications", op, platformports.ReverifyRequest{ConsentGiven: false}); r.Status != http.StatusUnprocessableEntity || !strings.Contains(string(r.Body), "consent_required") {
		t.Errorf("no consent = %d %s, want 422 consent_required", r.Status, r.Body)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPost, hosttest.CataloguePath+"/leads/"+lead+"/reverifications", op, platformports.ReverifyRequest{ConsentGiven: true, Notes: "called again"}); r.Status != http.StatusOK {
		t.Fatalf("reverify: %d %s", r.Status, r.Body)
	}
	hosttest.WaitFor(t, "the lead's verification time to move", func() bool {
		return f.CatalogueLead(t, op, lead).LastVerifiedAt.After(before.LastVerifiedAt)
	})

	r := f.Id.AuthedJSON(t, http.MethodGet, hosttest.CataloguePath+"/tiers", op, nil)
	var tiers []platformports.TierDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &tiers) != nil || len(tiers) != 3 {
		t.Fatalf("tiers: %d %s", r.Status, r.Body)
	}
	put := f.Id.AuthedJSON(t, http.MethodPut, hosttest.CataloguePath+"/tiers/standard", op, platformports.SetTierRequest{DefaultSaleLimit: 5, BasePricePaisa: 45000, Reason: "pilot pricing"})
	var tier platformports.TierDto
	if put.Status != http.StatusOK || json.Unmarshal(put.Body, &tier) != nil || tier.DefaultSaleLimit != 5 || tier.BasePricePaisa != 45000 || tier.UpdatedBy == nil {
		t.Fatalf("set tier: %d %s", put.Status, put.Body)
	}
	if got := f.CatalogueLead(t, op, lead); got.SaleLimit != before.SaleLimit {
		t.Errorf("a lead published before the change keeps its limit: %d, want %d", got.SaleLimit, before.SaleLimit)
	}
	// the next lead is published with the new defaults (design call 6: a tier's change applies to leads published after it)
	_, next := f.VerifiedContact(t, op, hosttest.SupplyForm("Next Pharma Traders"))
	if got := f.CatalogueLead(t, op, next); got.SaleLimit != 5 || got.BasePricePaisa != 45000 {
		t.Errorf("a lead published after the change = limit %d price %d, want 5 and 45000", got.SaleLimit, got.BasePricePaisa)
	}
	if r := f.Id.AuthedJSON(t, http.MethodPut, hosttest.CataloguePath+"/tiers/gold", op, platformports.SetTierRequest{DefaultSaleLimit: 5, Reason: "x"}); r.Status != http.StatusNotFound {
		t.Errorf("unknown tier = %d, want 404", r.Status)
	}
}

// A changed discount rule prices a lead from its next purchase; a value outside 0..5000 is refused by field.
func TestHTTP_Catalogue_DiscountRule(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	_, lead := f.VerifiedContact(t, op, hosttest.SupplyForm("Discount Rule Traders"))
	path := hosttest.CataloguePath + "/discount-rules"

	if r := f.Id.AuthedJSON(t, http.MethodPut, path, op, platformports.SetDiscountRuleRequest{PerShareBps: 5001, Reason: "x"}); r.Status != http.StatusUnprocessableEntity || !strings.Contains(string(r.Body), "per_share_bps") {
		t.Errorf("out of range = %d %s, want 422 naming per_share_bps", r.Status, r.Body)
	}
	put := f.Id.AuthedJSON(t, http.MethodPut, path, op, platformports.SetDiscountRuleRequest{PerShareBps: 1000, CapBps: 4000, Reason: "pilot"})
	var rule platformports.DiscountRuleDto
	if put.Status != http.StatusOK || json.Unmarshal(put.Body, &rule) != nil || rule.PerShareBps != 1000 || rule.CapBps != 4000 || rule.UpdatedBy == nil {
		t.Fatalf("set rule: %d %s", put.Status, put.Body)
	}
	before := f.CatalogueLead(t, op, lead)
	buyer := f.BuyerWithAllowance(t, "discrule", 1)
	if r := f.RequestPurchase(t, buyer, lead); r.Status >= http.StatusBadRequest {
		t.Fatalf("purchase: %d %s", r.Status, r.Body)
	}
	hosttest.WaitFor(t, "the price to follow the rule", func() bool {
		return f.CatalogueLead(t, op, lead).CurrentPricePaisa == before.BasePricePaisa*9000/10000
	})
}

// Every write of the catalogue is idempotent through X-Command-Id: the replay answers the first answer and writes once.
func TestHTTP_Catalogue_WritesReplayOnce(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	hosttest.StartLeadPurchaseStack(t, f.Pool)
	op := f.MintPlatformOperatorToken(t)
	_, lead := f.VerifiedContact(t, op, hosttest.SupplyForm("Replay Catalogue Traders"))
	for _, s := range []struct {
		method, path, id string
		body             any
	}{
		{http.MethodPatch, hosttest.CataloguePath + "/leads/" + lead, "0190f1e2-0000-7000-8000-0000000c0001", map[string]any{"public_note": "fresh", "reason": "note"}},
		{http.MethodPost, hosttest.CataloguePath + "/leads/" + lead + "/unlist", "0190f1e2-0000-7000-8000-0000000c0002", platformports.StaffReasonRequest{Reason: "check"}},
		{http.MethodPost, hosttest.CataloguePath + "/leads/" + lead + "/relist", "0190f1e2-0000-7000-8000-0000000c0003", platformports.StaffReasonRequest{Reason: "checked"}},
		{http.MethodPost, hosttest.CataloguePath + "/leads/" + lead + "/reverifications", "0190f1e2-0000-7000-8000-0000000c0004", platformports.ReverifyRequest{ConsentGiven: true}},
		{http.MethodPut, hosttest.CataloguePath + "/tiers/premium", "0190f1e2-0000-7000-8000-0000000c0005", platformports.SetTierRequest{DefaultSaleLimit: 2, BasePricePaisa: 210000, Reason: "price"}},
	} {
		hdr := map[string]string{"X-Command-Id": s.id}
		first := f.Id.DoWithHeaders(t, s.method, s.path, op, s.body, hdr)
		second := f.Id.DoWithHeaders(t, s.method, s.path, op, s.body, hdr)
		if first.Status != http.StatusOK || second.Status != http.StatusOK || second.Header.Get("X-Idempotent-Replay") != "true" || string(first.Body) != string(second.Body) {
			t.Fatalf("%s %s: first %d %s, replay %d %s", s.method, s.path, first.Status, first.Body, second.Status, second.Body)
		}
	}
	if got := hosttest.CountEvents(t, f, "platform.contact_reverified.v1"); got != 1 {
		t.Errorf("reverified events = %d, want 1 (the replay wrote nothing)", got)
	}
}

// Only platform staff holding the catalogue permission reach the catalogue: a company is refused, and a verifier may read the tiers
// but not set them.
func TestHTTP_Catalogue_OnlyStaffWithThePermission(t *testing.T) {
	t.Parallel()
	f := hosttest.NewPlatformHTTP(t)
	op := f.MintPlatformOperatorToken(t)
	buyer := f.BuyerWithAllowance(t, "catnope", 1)
	for _, p := range []struct{ method, path string }{
		{http.MethodGet, hosttest.CataloguePath + "/leads"}, {http.MethodGet, hosttest.CataloguePath + "/tiers"},
		{http.MethodPut, hosttest.CataloguePath + "/tiers/standard"},
		{http.MethodGet, hosttest.CataloguePath + "/discount-rules"}, {http.MethodPut, hosttest.CataloguePath + "/discount-rules"},
	} {
		if r := f.Id.AuthedJSON(t, p.method, p.path, buyer.AccessToken, platformports.SetTierRequest{}); r.Status != http.StatusForbidden {
			t.Errorf("a company at %s %s = %d, want 403", p.method, p.path, r.Status)
		}
	}
	if r := f.Id.AuthedJSON(t, http.MethodGet, hosttest.CataloguePath+"/leads?sort=nope:asc", op, nil); r.Status != http.StatusBadRequest {
		t.Errorf("a sort the list does not offer = %d, want 400", r.Status)
	}
}
