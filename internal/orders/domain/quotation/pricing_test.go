package quotation_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

func catalogPrice() quotation.CatalogPrice {
	return quotation.CatalogPrice{
		ProductID: "p-1", SKU: "AMOX-500", Name: "Amoxicillin 500", Active: true,
		MrpPaise: 10000, DefaultSaleRatePaise: 8000, GstRateBps: 1200,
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
		{name: "the discount rounds half up to the paisa", price: func(p *quotation.CatalogPrice) { p.DefaultSaleRatePaise = 333 },
			req: quotation.LineRequest{ProductID: "p-1", Quantity: 1, DiscountBps: 150}, wantList: 333, wantSale: 328, wantMrp: 10000},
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
			require.Equal(t, int32(1200), li.GstRateBps)
			require.Equal(t, tc.req.Quantity, li.Quantity)
		})
	}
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
