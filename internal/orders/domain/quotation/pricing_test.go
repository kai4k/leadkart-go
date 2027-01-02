package quotation_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

func catalogPrice() quotation.CatalogPrice {
	return quotation.CatalogPrice{
		ProductID: "p-1", SKU: "AMOX-500", Name: "Amoxicillin 500", Active: true,
		MrpPaise: 10000, DefaultSaleRatePaise: 8000, GstRateBps: 500, GSTRateSet: true, HSN: "3004",
	}
}

// priced is a complete catalogue entry named name, changed by each option.
func priced(name string, opts ...func(*quotation.CatalogPrice)) quotation.CatalogPrice {
	p := catalogPrice()
	p.ProductID, p.Name = "p1", name
	for _, o := range opts {
		o(&p)
	}
	return p
}

func withHSN(hsn string) func(*quotation.CatalogPrice) {
	return func(p *quotation.CatalogPrice) { p.HSN = hsn }
}

// PUR-I26: the line's HSN and GST rate come from the product master with its price.
func TestPriceLine_StampsHSNAndRateFromTheMaster(t *testing.T) {
	t.Parallel()
	p := catalogPrice()
	p.HSN = "30049099"
	li, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p-1", Quantity: 2}, p)
	require.NoError(t, err)
	require.Equal(t, "30049099", li.HSN)
	require.Equal(t, int32(500), li.GstRateBps)
}

// GSTR-1 needs an HSN on every taxable sale: a product without one stops quoting, and the refusal
// names the product (to link to it) and the line (items[i].product_id).
func TestPriceLine_MissingHSNNamesTheProduct(t *testing.T) {
	t.Parallel()
	_, err := quotation.PriceLines([]quotation.LineRequest{{ProductID: "p1", Quantity: 1}}, map[string]quotation.CatalogPrice{"p1": priced("NEMOCIN 500 INJ", withHSN(""))})
	var m *completeness.MissingError
	require.ErrorAs(t, err, &m)
	require.Equal(t, completeness.MissingError{Kind: "product", RecordID: "p1", RecordName: "NEMOCIN 500 INJ", Field: "hsn_code", Action: "quoting", Path: "items[0].product_id"}, *m)

	// blank is missing too, and the path names the line it is on
	_, err = quotation.PriceLines([]quotation.LineRequest{{ProductID: "p-1", Quantity: 1}, {ProductID: "p1", Quantity: 1}},
		map[string]quotation.CatalogPrice{"p-1": catalogPrice(), "p1": priced("NEMOCIN 500 INJ", withHSN("   "))})
	require.ErrorAs(t, err, &m)
	require.Equal(t, "items[1].product_id", m.Path)
	require.ErrorIs(t, err, completeness.ErrMissingField)
}

// A product imported without a GST rate is never quoted at a silent 0%.
func TestPriceLine_MissingGSTRate(t *testing.T) {
	t.Parallel()
	p := priced("NEMOCIN 500 INJ", func(p *quotation.CatalogPrice) { p.GSTRateSet, p.GstRateBps = false, 0 })
	_, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p1", Quantity: 1}, p)
	var m *completeness.MissingError
	require.ErrorAs(t, err, &m)
	require.Equal(t, completeness.MissingError{Kind: "product", RecordID: "p1", RecordName: "NEMOCIN 500 INJ", Field: "gst_rate", Action: "quoting"}, *m)

	// a set 0% rate is a rate
	zero := priced("NEMOCIN 500 INJ", func(p *quotation.CatalogPrice) { p.GstRateBps = 0 })
	li, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p1", Quantity: 1}, zero)
	require.NoError(t, err)
	require.Zero(t, li.GstRateBps)
}

// Ruling 9: a product whose sellable batches carry no MRP cannot be quoted (no rate can be checked
// against the printed price).
func TestPriceLine_SellableBatchesWithoutMRP(t *testing.T) {
	t.Parallel()
	withoutMRP := func(p *quotation.CatalogPrice) {
		p.MrpPaise, p.MRPMissing, p.MRPMissingBatch = 0, true, quotation.BatchRef{ID: "b1", Number: "NB24"}
	}
	want := completeness.MissingError{Kind: "batch", RecordID: "b1", RecordName: "NB24", Field: "mrp", Action: "quoting", Path: "items[0].product_id"}
	// The MRP is filled on the batch, so the refusal names the batch the user opens to fill it (review
	// t4 m2: the batch gap table row, mrp blocks quoting).
	_, err := quotation.PriceLines([]quotation.LineRequest{{ProductID: "p1", Quantity: 1}}, map[string]quotation.CatalogPrice{"p1": priced("NEMOCIN 500 INJ", withoutMRP)})
	var m *completeness.MissingError
	require.ErrorAs(t, err, &m)
	require.Equal(t, want, *m)
	require.Equal(t, []completeness.Action{completeness.ActionQuoting, completeness.ActionInvoicing}, completeness.GapOf(completeness.KindBatch, m.Field).Blocks)

	// Review t4 m1: without a sale rate either, the gap is still the answer, never product_unpriced.
	noRate := priced("NEMOCIN 500 INJ", withoutMRP, func(p *quotation.CatalogPrice) { p.DefaultSaleRatePaise = 0 })
	_, err = quotation.PriceLines([]quotation.LineRequest{{ProductID: "p1", Quantity: 1}}, map[string]quotation.CatalogPrice{"p1": noRate})
	require.ErrorAs(t, err, &m)
	require.Equal(t, want, *m)
}

// Review t4 m1: a gap in the master is answered before the price, so an imported product without a
// sale rate names its missing field; product_unpriced is left for a complete product with no price
// at all (no sale rate and no sellable stock).
func TestPriceLine_AGapIsAnsweredBeforeTheMissingPrice(t *testing.T) {
	t.Parallel()
	noPrice := func(p *quotation.CatalogPrice) { p.DefaultSaleRatePaise, p.MrpPaise = 0, 0 }
	_, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p1", Quantity: 1}, priced("NEMOCIN 500 INJ", noPrice, withHSN("")))
	var m *completeness.MissingError
	require.ErrorAs(t, err, &m)
	require.Equal(t, "hsn_code", m.Field)

	_, err = quotation.PriceLine(quotation.LineRequest{ProductID: "p1", Quantity: 1}, priced("NEMOCIN 500 INJ", noPrice))
	require.ErrorIs(t, err, quotation.ErrProductUnpriced)
}

// Ruling 9: a product with no sellable stock quotes as before, from its sale rate.
func TestPriceLine_AProductWithoutStockStillQuotes(t *testing.T) {
	t.Parallel()
	p := priced("NEMOCIN 500 INJ", func(p *quotation.CatalogPrice) { p.MrpPaise, p.MRPMissing = 0, false })
	li, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p1", Quantity: 1}, p)
	require.NoError(t, err)
	require.Equal(t, int64(8000), li.UnitSalePaise)
	require.Zero(t, li.UnitMrpPaise)
}

// GST 2.0 is the only rate rule: a line carries 0, 5, 18 or 40%, never the retired 12% or 28%.
func TestLineItem_RateIsAGSTSlab(t *testing.T) {
	t.Parallel()
	li, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p-1", Quantity: 1}, catalogPrice())
	require.NoError(t, err)
	for _, rate := range []int32{0, 500, 1800, 4000} {
		li.GstRateBps = rate
		require.NoError(t, li.Validate(), "rate %d", rate)
	}
	for _, rate := range []int32{-1, 1200, 2800, 4001} {
		li.GstRateBps = rate
		require.ErrorIs(t, li.Validate(), quotation.ErrInvalid, "rate %d", rate)
	}
}

// TestPriceLine: every money figure of a line comes from the product master; the caller's only say is
// the quantity and the discount off the list rate.
func TestPriceLine(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		price    func(p *quotation.CatalogPrice)
		req      quotation.LineRequest
		wantErr  error
		wantList int64
		wantSale int64
		wantMrp  int64
	}{
		{name: "no discount sells at the list rate", req: quotation.LineRequest{ProductID: "p-1", Quantity: 3},
			wantList: 8000, wantSale: 8000, wantMrp: 10000},
		{name: "a discount comes off the list rate", req: quotation.LineRequest{ProductID: "p-1", Quantity: 1, DiscountBps: 500},
			wantList: 8000, wantSale: 7600, wantMrp: 10000},
		// APR-M2: the discount amount rounds DOWN (4.995 paise off is 4), so the sale rate never implies
		// more than the stated discount
		{name: "the discount amount rounds down to the paisa", price: func(p *quotation.CatalogPrice) { p.DefaultSaleRatePaise = 333 },
			req: quotation.LineRequest{ProductID: "p-1", Quantity: 1, DiscountBps: 150}, wantList: 333, wantSale: 329, wantMrp: 10000},
		{name: "199 paise at 5% sells at 190 (4.52% off), never 189 (5.03%)", price: func(p *quotation.CatalogPrice) { p.DefaultSaleRatePaise = 199 },
			req: quotation.LineRequest{ProductID: "p-1", Quantity: 1, DiscountBps: 500}, wantList: 199, wantSale: 190, wantMrp: 10000},
		{name: "no sale rate falls back to the MRP", price: func(p *quotation.CatalogPrice) { p.DefaultSaleRatePaise = 0 },
			req: quotation.LineRequest{ProductID: "p-1", Quantity: 1}, wantList: 10000, wantSale: 10000, wantMrp: 10000},
		{name: "an inactive product is refused", price: func(p *quotation.CatalogPrice) { p.Active = false },
			req: quotation.LineRequest{ProductID: "p-1", Quantity: 1}, wantErr: quotation.ErrProductInactive},
		{name: "a product with no rate and no MRP is refused", price: func(p *quotation.CatalogPrice) { p.DefaultSaleRatePaise, p.MrpPaise = 0, 0 },
			req: quotation.LineRequest{ProductID: "p-1", Quantity: 1}, wantErr: quotation.ErrProductUnpriced},
		{name: "a negative discount is refused", req: quotation.LineRequest{ProductID: "p-1", Quantity: 1, DiscountBps: -1}, wantErr: quotation.ErrInvalid},
		{name: "a whole discount is refused (nothing is sold free)", req: quotation.LineRequest{ProductID: "p-1", Quantity: 1, DiscountBps: 10000}, wantErr: quotation.ErrInvalid},
		{name: "a list rate above the MRP is refused (DPCO)", price: func(p *quotation.CatalogPrice) { p.DefaultSaleRatePaise = 12000 },
			req: quotation.LineRequest{ProductID: "p-1", Quantity: 1}, wantErr: quotation.ErrInvalid},
		{name: "a zero quantity is refused", req: quotation.LineRequest{ProductID: "p-1"}, wantErr: quotation.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := catalogPrice()
			if tc.price != nil {
				tc.price(&p)
			}
			li, err := quotation.PriceLine(tc.req, p)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantList, li.ListRatePaise)
			require.Equal(t, tc.wantSale, li.UnitSalePaise)
			require.Equal(t, tc.wantMrp, li.UnitMrpPaise)
			require.Equal(t, tc.req.DiscountBps, li.DiscountBps)
			require.Equal(t, "AMOX-500", li.SKU)
			require.Equal(t, "Amoxicillin 500", li.Description)
			require.Equal(t, int32(500), li.GstRateBps)
			require.Equal(t, tc.req.Quantity, li.Quantity)
		})
	}
}

// TestPriceLine_ATypedRate: where allowed, a typed rate is the sale rate itself, never above the list
// rate; its discount is measured from it and rounded UP to the basis point, so the limits and the
// approvals see it whole; it never rides with a discount.
func TestPriceLine_ATypedRate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rate     int64
		bps      int32
		wantErr  error
		wantSale int64
		wantBps  int32
	}{
		"a rate at the list is no discount":                  {rate: 8000, wantSale: 8000, wantBps: 0},
		"7,360 of 8,000 is 8% off":                           {rate: 7360, wantSale: 7360, wantBps: 800},
		"7,999 of 8,000 is 0.0125%: two basis points, not 0": {rate: 7999, wantSale: 7999, wantBps: 2},
		"above the list rate is refused":                     {rate: 8001, wantErr: quotation.ErrInvalid},
		"a negative rate is refused":                         {rate: -1, wantErr: quotation.ErrInvalid},
		"a rate with a discount is refused":                  {rate: 7000, bps: 100, wantErr: quotation.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			li, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p-1", Quantity: 1, DiscountBps: tc.bps, RatePaise: tc.rate}, catalogPrice())
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantSale, li.UnitSalePaise)
			require.Equal(t, tc.wantBps, li.DiscountBps)
			require.Equal(t, int64(8000), li.ListRatePaise)
			require.True(t, li.RateOverridden)
		})
	}
	li, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p-1", Quantity: 1, DiscountBps: 500}, catalogPrice())
	require.NoError(t, err)
	require.False(t, li.RateOverridden, "a discount line is not a typed rate")
}

// TestCheckRateOverride: a typed rate needs the company's switch AND the caller's permission; lines
// without one pass either way.
func TestCheckRateOverride(t *testing.T) {
	t.Parallel()
	plain := []quotation.LineRequest{{ProductID: "p-1", Quantity: 1, DiscountBps: 300}}
	typed := []quotation.LineRequest{{ProductID: "p-1", Quantity: 1}, {ProductID: "p-2", Quantity: 1, RatePaise: 7000}}
	require.NoError(t, quotation.CheckRateOverride(plain, false, false))
	require.ErrorIs(t, quotation.CheckRateOverride(typed, false, true), quotation.ErrRateOverrideNotAllowed, "the company does not allow typed rates")
	require.ErrorIs(t, quotation.CheckRateOverride(typed, true, false), quotation.ErrRateOverrideNotAllowed, "the caller may not type one")
	require.NoError(t, quotation.CheckRateOverride(typed, true, true))
}

func TestPriceLines_UnknownProductIsRefused(t *testing.T) {
	t.Parallel()
	_, err := quotation.PriceLines([]quotation.LineRequest{{ProductID: "missing", Quantity: 1}}, map[string]quotation.CatalogPrice{})
	require.ErrorIs(t, err, quotation.ErrProductNotFound)
}

func TestPriceLines_CapsTheLineCount(t *testing.T) {
	t.Parallel()
	reqs := make([]quotation.LineRequest, quotation.MaxLineItems+1)
	_, err := quotation.PriceLines(reqs, nil)
	require.ErrorIs(t, err, quotation.ErrInvalid)
}

// TestDiscountPolicy: the company's switch and cap apply to everyone, before any approval.
func TestDiscountPolicy(t *testing.T) {
	t.Parallel()
	line := func(bps int32) quotation.LineItem {
		li, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p-1", Quantity: 1, DiscountBps: bps}, catalogPrice())
		require.NoError(t, err)
		return li
	}
	require.NoError(t, quotation.CheckDiscountPolicy([]quotation.LineItem{line(0)}, false, 0), "no discount passes with discounts off")
	require.ErrorIs(t, quotation.CheckDiscountPolicy([]quotation.LineItem{line(0), line(1)}, false, 10000), quotation.ErrDiscountDisabled)
	require.NoError(t, quotation.CheckDiscountPolicy([]quotation.LineItem{line(1500)}, true, 1500), "at the cap passes")
	err := quotation.CheckDiscountPolicy([]quotation.LineItem{line(1501)}, true, 1500)
	require.ErrorIs(t, err, quotation.ErrDiscountOverCap)
	require.NotErrorIs(t, err, quotation.ErrDiscountDisabled)
	require.Equal(t, int32(1500), quotation.MaxDiscountBps([]quotation.LineItem{line(200), line(1500), line(0)}))
}

func TestPriceLine_ListRateSources(t *testing.T) {
	t.Parallel()
	base := quotation.CatalogPrice{ProductID: "p", SKU: "S", Name: "n", Active: true, MrpPaise: 10_000, DefaultSaleRatePaise: 8_000, GSTRateSet: true, HSN: "3004"}
	line := func(p quotation.CatalogPrice) quotation.LineItem {
		t.Helper()
		li, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p", Quantity: 1}, p)
		if err != nil {
			t.Fatal(err)
		}
		return li
	}
	listed := base
	listed.PriceListRatePaise, listed.PriceListID = 7_000, "list-1"
	if li := line(listed); li.ListRatePaise != 7_000 || li.UnitSalePaise != 7_000 || li.PriceSource != "list-1" {
		t.Errorf("price list: %+v", li)
	}
	if li := line(base); li.ListRatePaise != 8_000 || li.PriceSource != quotation.PriceFromProduct {
		t.Errorf("product: %+v", li)
	}
	mrp := base
	mrp.DefaultSaleRatePaise, mrp.PTSRateMissing = 0, true
	if li := line(mrp); li.ListRatePaise != 10_000 || li.PriceSource != quotation.PriceFromMRP || !li.PTSRateMissing {
		t.Errorf("mrp: %+v", li)
	}
	over := base
	over.PriceListRatePaise, over.PriceListID = 10_001, "list-1"
	if _, err := quotation.PriceLine(quotation.LineRequest{ProductID: "p", Quantity: 1}, over); !errors.Is(err, quotation.ErrInvalid) {
		t.Errorf("list rate above MRP: %v", err)
	}
}
