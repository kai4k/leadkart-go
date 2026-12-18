package ports_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount/leadaccounttest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
	"github.com/leadkart/leadkart-go/internal/platform/ports"
)

const (
	purchaseA = "01a285f2-17a8-7b55-a0a4-415d907a57f1"
	purchaseB = "01a285f2-17a8-7b55-a0a4-415d907a57f2"
)

func purchasesApp(t *testing.T) (app.Application, *platformtest.FakePurchases) {
	t.Helper()
	sealPlatformSpecs(t)
	a, _, _ := buildApp(t)
	p := &platformtest.FakePurchases{}
	a.Queries.ListPurchases = query.NewListPurchasesHandler(p, func() time.Time { return browseNow })
	return a, p
}

func purchaseClaims() []string {
	return []string{permission.IdentityPermissions.Marketplace.Purchases.Read}
}

func record(id, state string, at time.Time) query.PurchaseRecord {
	mode, amount := "complimentary", int64(0)
	r := query.PurchaseRecord{Purchase: platformlead.PurchaseSnapshot{
		ID: platformlead.PurchaseID(id), LeadID: platformlead.ID("01a285f2-17a8-7b55-a0a4-415d907a5700"), TenantID: "t", MembershipID: "m",
		State: platformlead.PurchaseState(state), ListPricePaisa: 50000, PurchasedAt: at, RequestedAt: at,
	}}
	switch state {
	case "confirmed":
		r.Purchase.PricingMode, r.Purchase.AmountPaisa = mode, &amount
		r.Lead = &query.LeadFacts{MaskedName: "R*** S***", City: "Pune", District: "Pune", State: "Maharashtra", Tier: "standard"}
	case "failed":
		r.Purchase.FailureCode = "allowance_exhausted"
	}
	return r
}

// A failed purchase is a row of My purchases that says why it failed and shows nothing of the lead; a confirmed free one
// shows the list price beside the 0 it cost.
func TestListPurchases_ShowsAFailedOneWithItsReasonAndNoLead(t *testing.T) {
	t.Parallel()
	a, p := purchasesApp(t)
	p.Records = []query.PurchaseRecord{record(purchaseA, "confirmed", browseNow.Add(-time.Hour)), record(purchaseB, "failed", browseNow.Add(-2*time.Hour))}
	rec := doRequest(t, wireMux(t, tenantClaims(purchaseClaims()), a), "GET", "/api/v1/marketplace/purchases", nil)
	var page ports.ListPurchasesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK || len(page.Items) != 2 {
		t.Fatalf("%d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	ok, failed := page.Items[0], page.Items[1]
	if ok.AmountPaisa == nil || *ok.AmountPaisa != 0 || ok.ListPricePaisa != 50000 || ok.Lead == nil || ok.Lead.MaskedName != "R*** S***" {
		t.Errorf("confirmed free purchase = %+v, want 0 paid beside the 50000 list price and the masked lead", ok)
	}
	if failed.FailureCode == nil || *failed.FailureCode != "allowance_exhausted" || failed.Lead != nil {
		t.Errorf("failed purchase = %+v, want its failure_code and no lead", failed)
	}
	if page.Sort != "purchased_at:desc" {
		t.Errorf("sort = %q, want the default newest first", page.Sort)
	}
}

// What the filters turn into: repeated params, the dates as the IST days they name (inclusive), the search as tokens.
func TestListPurchases_FiltersAndSorts(t *testing.T) {
	t.Parallel()
	a, p := purchasesApp(t)
	mux := wireMux(t, tenantClaims(purchaseClaims()), a)
	rec := doRequest(t, mux, "GET", "/api/v1/marketplace/purchases?sort=purchased_at:asc&state=confirmed&state=failed&pricing_mode=complimentary&tier=standard"+
		"&purchased_from=2026-12-01&purchased_to=2026-12-02&q="+url.QueryEscape("Pune Anti"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	c := p.LastCall
	if c.Sort != "purchased_at:asc" || strings.Join(c.Filter.States, ",") != "confirmed,failed" || strings.Join(c.Filter.PricingModes, ",") != "complimentary" ||
		strings.Join(c.Filter.Tiers, ",") != "standard" || strings.Join(c.Filter.Q, ",") != "pune,anti" {
		t.Errorf("asked %+v", c)
	}
	// 2026-12-01 00:00 IST is 2026-11-30 18:30 UTC; the last day included, so the range ends where 2026-12-03 begins.
	wantFrom, wantTo := time.Date(2026, 11, 30, 18, 30, 0, 0, time.UTC), time.Date(2026, 12, 2, 18, 30, 0, 0, time.UTC)
	if c.Filter.From == nil || !c.Filter.From.Equal(wantFrom) || c.Filter.To == nil || !c.Filter.To.Equal(wantTo) {
		t.Errorf("range = %v .. %v, want %v .. %v", c.Filter.From, c.Filter.To, wantFrom, wantTo)
	}
	for _, bad := range []string{
		"state=declined", "pricing_mode=free", "tier=gold", "purchased_from=yesterday", "purchased_from=2026-12-02&purchased_to=2026-12-01",
		"q=a", "sort=lead_name:asc",
	} {
		if rec := doRequest(t, mux, "GET", "/api/v1/marketplace/purchases?"+bad, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", bad, rec.Code, rec.Body.String())
		}
	}
}

func TestListPurchases_NeedsThePurchasesReadPermission(t *testing.T) {
	t.Parallel()
	a, _ := purchasesApp(t)
	for _, perms := range [][]string{
		{permission.IdentityPermissions.Marketplace.Leads.Purchase}, // may buy and read their own one, but not list the company's
		{permission.IdentityPermissions.Marketplace.Leads.Browse},
	} {
		if rec := doRequest(t, wireMux(t, tenantClaims(perms), a), "GET", "/api/v1/marketplace/purchases", nil); rec.Code != http.StatusForbidden {
			t.Errorf("%v = %d, want 403", perms, rec.Code)
		}
	}
}

func TestListPurchases_ACursorOfAnotherSortIsInvalid(t *testing.T) {
	t.Parallel()
	a, p := purchasesApp(t)
	p.Records = []query.PurchaseRecord{record(purchaseA, "confirmed", browseNow), record(purchaseB, "confirmed", browseNow.Add(-time.Hour))}
	mux := wireMux(t, tenantClaims(purchaseClaims()), a)
	rec := doRequest(t, mux, "GET", "/api/v1/marketplace/purchases?page_size=1", nil)
	var page ports.ListPurchasesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.NextCursor == "" {
		t.Fatalf("first page %s", rec.Body.String())
	}
	if rec := doRequest(t, mux, "GET", "/api/v1/marketplace/purchases?sort=purchased_at:asc&cursor="+url.QueryEscape(page.NextCursor), nil); rec.Code != http.StatusBadRequest {
		t.Errorf("oldest-first with a newest-first cursor = %d, want 400", rec.Code)
	}
}

func walletApp(t *testing.T) (app.Application, *platformtest.FakeWalletEntries, *platformtest.FakeLeadAccountRepository) {
	t.Helper()
	sealPlatformSpecs(t)
	a, _, accounts := buildApp(t)
	e := &platformtest.FakeWalletEntries{}
	a.Queries.ListWalletEntries = query.NewListWalletEntriesHandler(e)
	return a, e, accounts
}

func walletClaims() []string { return []string{permission.IdentityPermissions.Marketplace.Wallet.Read} }

// The statement: lines of free uses and charges, the lead masked and only while the company still owns it; a declined
// request is never a line and `kind` does not offer it.
func TestWalletEntries_Pages(t *testing.T) {
	t.Parallel()
	a, e, _ := walletApp(t)
	e.Entries = []query.WalletEntry{
		{ID: "01a285f2-17a8-7b55-a0a4-415d907a57e1", Kind: "complimentary_use", PurchaseID: purchaseA, Lead: &query.WalletEntryLead{ID: "01a285f2-17a8-7b55-a0a4-415d907a5700", MaskedName: "R*** S***", City: "Pune"},
			ListPricePaisa: 50000, AllowanceUsedAfter: 2, At: browseNow},
		{ID: "01a285f2-17a8-7b55-a0a4-415d907a57e2", Kind: "charge", PurchaseID: purchaseB, AmountPaisa: 50000, ListPricePaisa: 50000, BalanceAfterPaisa: 100, At: browseNow.Add(-time.Hour)},
	}
	mux := wireMux(t, tenantClaims(walletClaims()), a)
	rec := doRequest(t, mux, "GET", "/api/v1/lead-wallet/entries?page_size=1", nil)
	var page ports.ListWalletEntriesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK || len(page.Items) != 1 || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("first page %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	if it := page.Items[0]; it.LeadID == nil || it.Lead == nil || it.Lead.MaskedName != "R*** S***" || it.AmountPaisa != 0 || it.ListPricePaisa != 50000 || it.AllowanceUsedAfter != 2 {
		t.Errorf("free use = %+v", it)
	}
	rec = doRequest(t, mux, "GET", "/api/v1/lead-wallet/entries", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &page) // arch-test:ignore-err — the status and the items are asserted next
	if len(page.Items) != 2 || page.Items[1].Lead != nil || page.Items[1].LeadID != nil {
		t.Errorf("a line of a lead the company no longer owns = %+v, want null lead and lead_id", page.Items)
	}
	// declined is not an entry kind; a date range is IST days; the sort offers the two directions
	for _, bad := range []string{"kind=declined", "at_from=today", "at_from=2026-12-02&at_to=2026-12-01", "sort=amount:desc"} {
		if rec := doRequest(t, mux, "GET", "/api/v1/lead-wallet/entries?"+bad, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", bad, rec.Code, rec.Body.String())
		}
	}
	if rec := doRequest(t, mux, "GET", "/api/v1/lead-wallet/entries?sort=at:asc&kind=charge&at_from=2026-12-01&at_to=2026-12-01", nil); rec.Code != http.StatusOK {
		t.Fatalf("asc %d %s", rec.Code, rec.Body.String())
	}
	c := e.LastCall
	if c.Sort != "at:asc" || strings.Join(c.Filter.Kinds, ",") != "charge" || c.Filter.From == nil || !c.Filter.To.Equal(c.Filter.From.Add(24*time.Hour)) {
		t.Errorf("asked %+v, want the charge kind and the one IST day", c)
	}
}

func TestWalletEntries_NeedsWalletRead(t *testing.T) {
	t.Parallel()
	a, _, _ := walletApp(t)
	if rec := doRequest(t, wireMux(t, tenantClaims(purchaseClaims()), a), "GET", "/api/v1/lead-wallet/entries", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d, want 403", rec.Code)
	}
}

// The summary of a free account: what is left of the allowance, today's use, the end date, and why buying is refused once it
// is used up. The ledger's declined lines are not part of it.
func TestWallet_ComplimentarySummary(t *testing.T) {
	t.Parallel()
	a, _, accounts := walletApp(t)
	claims := tenantClaims(walletClaims())
	tenant := leadaccount.TenantID(claims.TenantID)
	n := 2
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	leadaccounttest.SeedComplimentary(t, accounts, tenant, &n, now)
	read := func() ports.LeadWalletResponse {
		rec := doRequest(t, wireMux(t, claims, a), "GET", "/api/v1/lead-wallet", nil)
		var out ports.LeadWalletResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%d %s (%v)", rec.Code, rec.Body.String(), err)
		}
		return out
	}
	if w := read(); w.AllowanceLeft == nil || *w.AllowanceLeft != 2 || w.UsedToday != 0 || w.Block != nil {
		t.Fatalf("fresh = %+v", w)
	}
	for _, id := range []string{purchaseA, purchaseB} {
		if err := accounts.UpdateByID(t.Context(), tenant, func(l *leadaccount.LeadAccount) (bool, error) {
			_, err := l.Charge(id, 50000, now)
			return true, err
		}); err != nil {
			t.Fatal(err)
		}
	}
	w := read()
	if w.AllowanceUsed != 2 || w.AllowanceLeft == nil || *w.AllowanceLeft != 0 || w.UsedToday != 2 || w.Block == nil || *w.Block != leadaccount.CodeAllowanceExhausted {
		t.Errorf("used up = %+v, want 2 used, none left, blocked allowance_exhausted", w)
	}
}
