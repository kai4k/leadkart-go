package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// RW2-1 + PUR-I26: a quotation carries its totals, worked out by the one rule the order and the invoice
// use (common/gsttax: each head per line, rounded half up) on the revision's frozen place of supply,
// so the quote a customer accepts shows the number the order and the invoice will carry.
func TestQuotationView_CarriesTheOrdersTotals(t *testing.T) {
	t.Parallel()
	items := []quotation.LineItem{
		// 3 x 333 = 999 at 12%: within the state 59.94 per head -> 60 + 60
		{ProductID: "0190a000-0000-7000-8000-0000000000p1", SKU: "A", Description: "a", Quantity: 3, UnitMrpPaise: 400, UnitSalePaise: 333, GstRateBps: 1200, HSN: "30049099"},
		// 1 x 1001 at 5%: 25.025 per head -> 25 + 25
		{ProductID: "0190a000-0000-7000-8000-0000000000p2", SKU: "B", Description: "b", Quantity: 1, UnitMrpPaise: 1100, UnitSalePaise: 1001, GstRateBps: 500},
	}
	basis := quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}
	q, err := quotation.New(quotation.NewInput{
		ID: "0190a000-0000-7000-8000-0000000000q1", TenantID: scopeTenant, CustomerLeadID: "0190a000-0000-7000-8000-0000000000a1",
		InitialItems: items, CreatedByMembershipID: scopeMe, Now: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC), NumberSeq: 1,
		TaxBasis: basis,
	})
	require.NoError(t, err)
	v, err := query.QuotationViewOf(q)
	require.NoError(t, err)
	require.Equal(t, int64(2000), v.SubtotalPaise)
	require.Equal(t, int64(170), v.TaxPaise, "(60 + 60) + (25 + 25): each head per line")
	require.Equal(t, int64(2170), v.GrandTotalPaise)
	require.Equal(t, query.TaxView{CompanyState: "29", PlaceOfSupply: "29", CGSTPaise: 85, SGSTPaise: 85}, v.Tax)
	require.Equal(t, "30049099", v.Items[0].HSN)
	tot, err := quotation.ComputeTotals(items, basis, gsttax.Sales{})
	require.NoError(t, err)
	require.Equal(t, [3]int64{v.SubtotalPaise, v.TaxPaise, v.GrandTotalPaise}, [3]int64{tot.SubtotalPaise, tot.TaxPaise(), tot.GrandTotalPaise}, "the view and the order's rule agree")
}
