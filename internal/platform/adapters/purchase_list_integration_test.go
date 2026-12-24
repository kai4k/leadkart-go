//go:build integration

// arch-test:no-synctest — a real Postgres read; no clock to advance.
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-parallel — the purchases and the ledger are platform-wide rows the tests count.

package adapters_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/adapters"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead/platformleadtest"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

type purchaseWorld struct {
	f              *browseFixture
	tenant         platformlead.TenantID
	member, other  unverifiedcontact.MembershipID
	pA, pB, pC     string // the premium Pune one, the standard Goa one, the one that failed
	leadA, leadB   platformlead.ID
	leadC          platformlead.ID
	d1, d2, d3     time.Time
	purchases      *adapters.PurchaseReader
	entries        *adapters.WalletEntryReader
	listHandler    query.ListPurchasesHandler
	entriesHandler query.ListWalletEntriesHandler
}

// A company with an allowance of two: it buys a premium lead in Pune (day 1), a standard one in Goa (day 2), and is
// declined a third (day 3), whose purchase fails. Another member of the company also bought one (day 2).
// rawContactName is the real name of the first lead; no read of a purchase of it may carry it.
const rawContactName = "Ramesh Kumar Medical Stores"

// masked says the name is the masked form: stars, and neither the first nor the second word of the contact's own name.
func masked(name string) bool {
	return strings.Contains(name, "*") && !strings.Contains(name, "amesh") && !strings.Contains(name, "umar")
}

func newPurchaseWorld(t *testing.T) *purchaseWorld {
	t.Helper()
	f := newBrowseFixture(t)
	w := &purchaseWorld{
		f: f, tenant: newTenant(), member: unverifiedcontact.MembershipID(ids.NewV7().String()), other: unverifiedcontact.MembershipID(ids.NewV7().String()),
		d1: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), d2: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), d3: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
	}
	pool := platformPool(t)
	w.purchases, w.entries = adapters.NewPurchaseReader(pool, f.tx), adapters.NewWalletEntryReader(pool, f.tx)
	w.listHandler = query.NewListPurchasesHandler(w.purchases, func() time.Time { return w.d3.Add(time.Hour) })
	w.entriesHandler = query.NewListWalletEntriesHandler(w.entries)
	accounts := adapters.NewLeadAccountRepository(pool, f.tx)

	a, err := leadaccount.NewForTenant(leadaccount.TenantID(w.tenant), "Buyer Pharma", "buyer-"+w.tenant.String()[:8], w.d1)
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.Add(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	allowance := 2
	e, err := leadaccount.NewEntitlement(leadaccount.ModeComplimentary, &allowance, nil, nil, leadaccount.BusinessDay(w.d1))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.UpdateByID(t.Context(), leadaccount.TenantID(w.tenant), func(a *leadaccount.LeadAccount) (bool, error) {
		return true, a.ChangeEntitlement(e, ids.NewV7().String(), "pilot", w.d1)
	}); err != nil {
		t.Fatal(err)
	}
	premium := platformleadtest.Publish()
	premium.Tier, premium.SaleLimit, premium.BasePricePaisa = platformlead.TierPremium, 2, 90000
	w.leadA, _ = f.seed(seedSpec{name: rawContactName, city: "Pune", pub: premium})
	w.leadB, _ = f.seed(seedSpec{city: "Panaji", state: "Goa", pincode: "403001"})
	w.leadC, _ = f.seed(seedSpec{city: "Surat", state: "Gujarat", pincode: "395001"})

	answer := func(purchase string, at time.Time) {
		t.Helper()
		if err := accounts.UpdateByID(t.Context(), leadaccount.TenantID(w.tenant), func(a *leadaccount.LeadAccount) (bool, error) {
			_, err := a.Answer(purchase, 50000, at)
			return true, err
		}); err != nil {
			t.Fatal(err)
		}
	}
	buy := func(lead platformlead.ID, by unverifiedcontact.MembershipID, at time.Time) string {
		t.Helper()
		id := ids.NewV7().String()
		if err := f.leads.UpdateByID(t.Context(), lead, func(l *platformlead.PlatformLead) (bool, error) {
			if err := l.RequestPurchase(platformlead.PurchaseID(id), w.tenant, by, at); err != nil {
				return false, err
			}
			_, err := l.ConfirmPurchase(platformlead.PurchaseID(id), "complimentary", 0, at)
			return true, err
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	w.pA = buy(w.leadA, w.member, w.d1)
	answer(w.pA, w.d1)
	w.pB = buy(w.leadB, w.other, w.d2)
	answer(w.pB, w.d2)
	w.pC = ids.NewV7().String()
	if err := f.leads.UpdateByID(t.Context(), w.leadC, func(l *platformlead.PlatformLead) (bool, error) {
		if err := l.RequestPurchase(platformlead.PurchaseID(w.pC), w.tenant, w.member, w.d3); err != nil {
			return false, err
		}
		_, err := l.FailPurchase(platformlead.PurchaseID(w.pC), "allowance_exhausted", w.d3)
		return true, err
	}); err != nil {
		t.Fatal(err)
	}
	answer(w.pC, w.d3) // declined: the allowance is used up
	return w
}

var (
	newestPurchases = listquery.Sort{Key: query.SortPurchasedAt, Dir: listquery.Desc}
	oldestPurchases = listquery.Sort{Key: query.SortPurchasedAt, Dir: listquery.Asc}
)

func (w *purchaseWorld) list(t *testing.T, tenant platformlead.TenantID, only *unverifiedcontact.MembershipID, sort listquery.Sort, f query.PurchaseFilter) []query.PurchaseView {
	t.Helper()
	p, err := w.listHandler.Handle(t.Context(), query.ListPurchasesQuery{TenantID: tenant, OnlyMember: only, Sort: sort, Filter: f, PageSize: 100})
	if err != nil {
		t.Fatalf("list purchases: %v", err)
	}
	return p.Items
}

func purchaseIDs(v []query.PurchaseView) []string {
	out := make([]string, len(v))
	for i, p := range v {
		out[i] = p.ID
	}
	return out
}

func sameIDs(t *testing.T, what string, got []query.PurchaseView, want ...string) {
	t.Helper()
	g := purchaseIDs(got)
	if len(g) != len(want) {
		t.Fatalf("%s: %v, want %v", what, g, want)
	}
	for i := range want {
		if g[i] != want[i] {
			t.Fatalf("%s: %v, want %v", what, g, want)
		}
	}
}

func TestListPurchasesReader_SortsAndShowsAFailedOneWithNoLead(t *testing.T) {
	t.Parallel()
	w := newPurchaseWorld(t)
	got := w.list(t, w.tenant, nil, newestPurchases, query.PurchaseFilter{})
	sameIDs(t, "newest first", got, w.pC, w.pB, w.pA)
	sameIDs(t, "oldest first", w.list(t, w.tenant, nil, oldestPurchases, query.PurchaseFilter{}), w.pA, w.pB, w.pC)
	failed := got[0]
	if failed.State != "failed" || failed.FailureCode != "allowance_exhausted" || failed.Lead != nil {
		t.Errorf("failed purchase = %+v, want its reason and no lead", failed)
	}
	if ok := got[2]; ok.Lead == nil || !masked(ok.Lead.MaskedName) {
		t.Errorf("the list shows %+v for the purchased lead, want its masked name", ok.Lead)
	}
	if one, err := w.purchases.GetPurchase(t.Context(), platformlead.TenantID(w.tenant.String()), platformlead.PurchaseID(w.pA)); err != nil || one.Lead == nil || !masked(one.Lead.MaskedName) {
		t.Errorf("the purchase read shows %+v (%v), want the masked name", one.Lead, err)
	}
	if ok := got[2]; ok.Lead == nil || ok.Lead.City != "Pune" || ok.Lead.Tier != "premium" || ok.PricingMode != "complimentary" || ok.AmountPaisa == nil || *ok.AmountPaisa != 0 {
		t.Errorf("confirmed purchase = %+v", ok)
	}
	if _, err := w.purchases.GetPurchase(t.Context(), platformlead.TenantID(ids.NewV7().String()), platformlead.PurchaseID(w.pA)); !errors.Is(err, platformlead.ErrPurchaseNotFound) {
		t.Errorf("another company's read of the purchase = %v, want ErrPurchaseNotFound", err)
	}
	if other := w.list(t, newTenant(), nil, newestPurchases, query.PurchaseFilter{}); len(other) != 0 {
		t.Errorf("another company reads %d of this company's purchases", len(other))
	}
}

func TestListPurchasesReader_Filters(t *testing.T) {
	t.Parallel()
	w := newPurchaseWorld(t)
	from, to := leadaccount.BusinessDayStart(time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)), leadaccount.BusinessDayStart(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC))
	for _, c := range []struct {
		name string
		only *unverifiedcontact.MembershipID
		f    query.PurchaseFilter
		want []string
	}{
		{"state", nil, query.PurchaseFilter{States: []string{"failed"}}, []string{w.pC}},
		{"states", nil, query.PurchaseFilter{States: []string{"confirmed", "failed"}}, []string{w.pC, w.pB, w.pA}},
		{"pricing mode", nil, query.PurchaseFilter{PricingModes: []string{"paid"}}, nil},
		{"tier leaves a failed one out", nil, query.PurchaseFilter{Tiers: []string{"premium"}}, []string{w.pA}},
		{"search finds the lead's place", nil, query.PurchaseFilter{Q: []string{"pan"}}, []string{w.pB}},
		{"search of a failed one's place finds nothing", nil, query.PurchaseFilter{Q: []string{"surat"}}, nil},
		{"from", nil, query.PurchaseFilter{From: &from}, []string{w.pC, w.pB}},
		{"to excludes the end", nil, query.PurchaseFilter{To: &to}, []string{w.pB, w.pA}},
		{"day", nil, query.PurchaseFilter{From: &from, To: &to}, []string{w.pB}},
		{"a member's own", &w.member, query.PurchaseFilter{}, []string{w.pC, w.pA}},
		{"the other member's own", &w.other, query.PurchaseFilter{}, []string{w.pB}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sameIDs(t, c.name, w.list(t, w.tenant, c.only, newestPurchases, c.f), c.want...)
		})
	}
}

func TestListPurchasesReader_PagesEverySortWithNoRowTwice(t *testing.T) {
	t.Parallel()
	w := newPurchaseWorld(t)
	for _, s := range []listquery.Sort{newestPurchases, oldestPurchases} {
		seen := map[string]bool{}
		var cur pagination.Cursor
		for range 4 {
			p, err := w.listHandler.Handle(t.Context(), query.ListPurchasesQuery{TenantID: w.tenant, Sort: s, Cursor: cur, PageSize: 2})
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range p.Items {
				if seen[it.ID] {
					t.Fatalf("%s: %s twice", s, it.ID)
				}
				seen[it.ID] = true
			}
			if !p.HasMore {
				break
			}
			if cur, err = pagination.DecodeFor(p.NextCursor, pagination.BindTenant(pagination.ListPlatformPurchases, w.tenant), s.String(), pagination.ValueTime); err != nil {
				t.Fatal(err)
			}
		}
		if len(seen) != 3 {
			t.Errorf("%s walked %d of 3", s, len(seen))
		}
	}
}

func (w *purchaseWorld) statement(t *testing.T, sort listquery.Sort, f query.WalletEntryFilter) []query.WalletEntry {
	t.Helper()
	p, err := w.entriesHandler.Handle(t.Context(), query.ListWalletEntriesQuery{TenantID: leadaccount.TenantID(w.tenant), Sort: sort, Filter: f, PageSize: 100})
	if err != nil {
		t.Fatalf("statement: %v", err)
	}
	return p.Items
}

// The statement lists the two free uses, newest first, each with the lead's masked name and city; the declined request
// is not a line, whatever the filter.
func TestWalletEntriesReader_ListsUsesAndNeverADeclinedOne(t *testing.T) {
	t.Parallel()
	w := newPurchaseWorld(t)
	got := w.statement(t, query.WalletEntrySortNewest, query.WalletEntryFilter{})
	if len(got) != 2 || got[0].PurchaseID != w.pB || got[1].PurchaseID != w.pA {
		t.Fatalf("entries %+v, want the two uses newest first", got)
	}
	if e := got[1]; e.Kind != "complimentary_use" || e.AmountPaisa != 0 || e.ListPricePaisa != 50000 || e.AllowanceUsedAfter != 1 || e.Lead == nil || e.Lead.City != "Pune" || e.Lead.ID != w.leadA.String() || !masked(e.Lead.MaskedName) {
		t.Errorf("first use = %+v", e)
	}
	if asc := w.statement(t, query.WalletEntrySortOldest, query.WalletEntryFilter{}); len(asc) != 2 || asc[0].PurchaseID != w.pA {
		t.Errorf("oldest first = %+v", asc)
	}
	if declined := w.statement(t, query.WalletEntrySortNewest, query.WalletEntryFilter{Kinds: []string{"declined"}}); len(declined) != 0 {
		t.Errorf("a declined filter lists %d lines", len(declined))
	}
	if charges := w.statement(t, query.WalletEntrySortNewest, query.WalletEntryFilter{Kinds: []string{"charge"}}); len(charges) != 0 {
		t.Errorf("a charge filter lists %d lines of a free account", len(charges))
	}
	from, to := leadaccount.BusinessDayStart(time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)), leadaccount.BusinessDayStart(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC))
	if day := w.statement(t, query.WalletEntrySortNewest, query.WalletEntryFilter{From: &from, To: &to}); len(day) != 1 || day[0].PurchaseID != w.pB {
		t.Errorf("day 2 = %+v", day)
	}
	other, err := w.entriesHandler.Handle(t.Context(), query.ListWalletEntriesQuery{TenantID: leadaccount.TenantID(newTenant()), Sort: query.WalletEntrySortNewest, PageSize: 10})
	if err != nil || len(other.Items) != 0 {
		t.Errorf("another company reads %d lines (%v)", len(other.Items), err)
	}
}
