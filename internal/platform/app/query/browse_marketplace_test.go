package query_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

func qNow() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) }

func browseLeads(n int) []query.MarketplaceLead {
	out := make([]query.MarketplaceLead, n)
	for i := range out {
		out[i] = query.MarketplaceLead{
			ID:             "00000000-0000-7000-8000-00000000000" + string(rune('a'+i)),
			SaleLimit:      3,
			PurchaseCount:  1,
			PriceNowPaisa:  int64(100 + i),
			OrderValueRank: 2,
			LastVerifiedAt: qNow().Add(-time.Duration(i) * time.Hour),
		}
	}
	return out
}

func TestBrowseHandler_CursorStandsOnTheValueOfTheSort(t *testing.T) {
	t.Parallel()
	cases := []struct {
		sort   listquery.Sort
		check  func(t *testing.T, c pagination.Cursor, l query.MarketplaceLead)
		wantID bool
	}{
		{listquery.Sort{Key: query.SortLastVerifiedAt, Dir: listquery.Desc}, func(t *testing.T, c pagination.Cursor, l query.MarketplaceLead) {
			if !c.SortValue.Equal(l.LastVerifiedAt) {
				t.Fatalf("time cursor %v", c.SortValue)
			}
		}, true},
		{listquery.Sort{Key: query.SortPrice, Dir: listquery.Asc}, func(t *testing.T, c pagination.Cursor, l query.MarketplaceLead) {
			if c.Num == nil || *c.Num != l.PriceNowPaisa {
				t.Fatalf("price cursor %v", c.Num)
			}
		}, true},
		{listquery.Sort{Key: query.SortSlots, Dir: listquery.Desc}, func(t *testing.T, c pagination.Cursor, l query.MarketplaceLead) {
			if c.Num == nil || *c.Num != int64(l.SlotsLeft()) || !c.SortValue.Equal(l.LastVerifiedAt) {
				t.Fatalf("slots cursor %v %v", c.Num, c.SortValue)
			}
		}, true},
		{listquery.Sort{Key: query.SortOrderValue, Dir: listquery.Desc}, func(t *testing.T, c pagination.Cursor, l query.MarketplaceLead) {
			if c.Num == nil || *c.Num != int64(l.OrderValueRank) || !c.SortValue.Equal(l.LastVerifiedAt) {
				t.Fatalf("order value cursor %v %v", c.Num, c.SortValue)
			}
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.sort.String(), func(t *testing.T) {
			t.Parallel()
			fm := platformtest.NewFakeMarketplace()
			fm.Leads = browseLeads(4)
			h := query.NewBrowseMarketplaceHandler(fm, qNow)
			page, err := h.Handle(t.Context(), query.BrowseMarketplaceQuery{TenantID: platformlead.TenantID("t"), Sort: tc.sort, PageSize: 3})
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Items) != 3 || !page.HasMore || page.NextCursor == "" {
				t.Fatalf("page %d more=%v", len(page.Items), page.HasMore)
			}
			if fm.LastCall.Limit != 4 {
				t.Fatalf("asked for %d, want size+1", fm.LastCall.Limit)
			}
			c, err := pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListPlatformMarketplaceLeads, platformlead.TenantID("t")), tc.sort.String(), pagination.ValueTime)
			if tc.sort.Key != query.SortLastVerifiedAt {
				kind := pagination.ValueNum
				if tc.sort.Key == query.SortOrderValue || tc.sort.Key == query.SortSlots {
					kind = pagination.ValueTimeNum
				}
				c, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListPlatformMarketplaceLeads, platformlead.TenantID("t")), tc.sort.String(), kind)
			}
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, c, page.Items[2])
		})
	}
}

func TestBrowseHandler_VerifiedWithinDaysBecomesASince(t *testing.T) {
	t.Parallel()
	fm := platformtest.NewFakeMarketplace()
	h := query.NewBrowseMarketplaceHandler(fm, qNow)
	d := 30
	_, err := h.Handle(t.Context(), query.BrowseMarketplaceQuery{
		Sort: listquery.Sort{Key: query.SortLastVerifiedAt, Dir: listquery.Desc}, Filter: query.MarketplaceFilter{VerifiedWithinDays: &d}, PageSize: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := fm.LastCall.Filter.VerifiedSince
	if got == nil || !got.Equal(qNow().AddDate(0, 0, -30)) {
		t.Fatalf("since %v", got)
	}
}

func TestQuoteFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode string
		want int64
	}{
		{"complimentary", 0},
		{"paid", 500},
		{"unknown-mode", 500}, // an unrecognised mode is never free: it is quoted the list price
	} {
		q := query.QuoteFor(tc.mode, 500)
		if q.AmountPaisa != tc.want || q.ListPricePaisa != 500 || q.PricingMode != tc.mode {
			t.Errorf("%s: %+v, want amount %d", tc.mode, q, tc.want)
		}
	}
}

func TestMarketplaceLead_SlotsAndExclusive(t *testing.T) {
	t.Parallel()
	l := query.MarketplaceLead{SaleLimit: 1, PurchaseCount: 1}
	if l.SlotsLeft() != 0 || !l.Exclusive() {
		t.Fatalf("%+v", l)
	}
	if (query.MarketplaceLead{SaleLimit: 3, PurchaseCount: 5}).SlotsLeft() != 0 {
		t.Fatal("negative slots")
	}
}
