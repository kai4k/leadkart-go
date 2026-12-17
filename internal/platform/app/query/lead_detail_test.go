package query_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/platformtest"
)

func TestGetMarketplaceLead_AnswersTheDetailItHolds(t *testing.T) {
	t.Parallel()
	fm := platformtest.NewFakeMarketplace()
	id := platformlead.ID("00000000-0000-7000-8000-000000000001")
	fm.Details[id] = query.MarketplaceLeadDetail{PublicNote: "good", BasePaisa: 1000, Lead: query.MarketplaceLead{ID: id.String(), PriceNowPaisa: 900}}
	d, err := query.NewGetMarketplaceLeadHandler(fm).Handle(t.Context(), query.GetMarketplaceLeadQuery{TenantID: "t", LeadID: id})
	if err != nil || d.PublicNote != "good" {
		t.Fatalf("detail %+v, %v", d, err)
	}
	if got := d.VolumeDiscountBps(); got != 1000 {
		t.Errorf("volume discount = %d bps, want 1000", got)
	}
}

func TestGetMarketplaceLead_AnUnknownLeadIsNotFound(t *testing.T) {
	t.Parallel()
	_, err := query.NewGetMarketplaceLeadHandler(platformtest.NewFakeMarketplace()).Handle(t.Context(), query.GetMarketplaceLeadQuery{TenantID: "t", LeadID: "x"})
	if !errors.Is(err, platformlead.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestVolumeDiscountBps_NoneAtOrAboveTheBase(t *testing.T) {
	t.Parallel()
	for _, d := range []query.MarketplaceLeadDetail{{}, {BasePaisa: 500, Lead: query.MarketplaceLead{PriceNowPaisa: 500}}} {
		if d.VolumeDiscountBps() != 0 {
			t.Errorf("%+v has a discount", d)
		}
	}
}
