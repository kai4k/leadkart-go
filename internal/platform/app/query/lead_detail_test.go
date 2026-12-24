package query_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/platform/app/query"
)

func TestVolumeDiscountBps(t *testing.T) {
	t.Parallel()
	price := func(base, now int64) query.MarketplaceLeadDetail {
		return query.MarketplaceLeadDetail{BasePaisa: base, Lead: query.MarketplaceLead{PriceNowPaisa: now}}
	}
	for _, tc := range []struct {
		d    query.MarketplaceLeadDetail
		want int
	}{{price(0, 0), 0}, {price(500, 500), 0}, {price(1000, 900), 1000}} {
		if got := tc.d.VolumeDiscountBps(); got != tc.want {
			t.Errorf("%+v: volume discount = %d bps, want %d", tc.d, got, tc.want)
		}
	}
}
